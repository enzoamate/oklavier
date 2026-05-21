//! OAuth-broker flow with PKCE.
//!
//! Unlike standard OIDC where the desktop talks directly to Keycloak,
//! we go through Oklavier's own broker endpoints:
//!
//!   1. login_start: generate verifier + challenge + state. Build URL
//!      pointing at the dashboard's /auth/desktop consent page. The
//!      frontend handles re-login via Keycloak if no cookie is present;
//!      our code path doesn't care.
//!
//!   2. (browser bounces to oklavier://auth-callback?code=...&state=...)
//!      Deep-link plugin routes the URL back into the running process.
//!      Frontend calls login_complete with code + state.
//!
//!   3. login_complete: POST {code, code_verifier, redirect_uri} to
//!      /api/auth/desktop/token. Server validates PKCE, returns access
//!      + refresh JWTs. We persist them in the OS keychain.
//!
//! refresh_access_token: POST /api/auth/refresh with the stored refresh
//! token. Reuses the same endpoint the web frontend uses.

use base64::Engine;
use rand::RngCore;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::sync::Mutex;

use crate::config::AppConfig;

/// In-memory cache of PKCE verifiers indexed by `state`. Primary store.
/// Also mirrored to disk via persist_pending() so the verifier survives
/// the deep-link callback when it spawns a fresh app process — common
/// on Linux where the running window may have been closed before the
/// browser bounces oklavier:// back, and the OS starts a new instance.
static PENDING: Mutex<Vec<Pending>> = Mutex::new(Vec::new());

#[derive(Serialize, Deserialize, Clone)]
struct Pending {
    state: String,
    verifier: String,
    /// Unix seconds the entry was created — used to age out stale records
    /// (5 min cap) so a stolen pending.json can't be replayed forever.
    created_at: u64,
}

const PENDING_TTL_SECS: u64 = 300;

// KEYRING_SERVICE removed when we dropped the `keyring` crate in favor of
// file-based token storage (Linux Secret Service was unreliable on a few
// distros that ship with no D-Bus session). The two key names below are
// now just on-disk filenames inside ~/.local/share/oklavier-desktop/.
const KEYRING_ACCESS_KEY: &str = "access_token";
const KEYRING_REFRESH_KEY: &str = "refresh_token";

#[derive(Serialize, Deserialize)]
pub struct StartResponse {
    pub state: String,
    pub auth_url: String,
}

#[tauri::command]
pub fn login_start() -> Result<StartResponse, String> {
    let cfg = AppConfig::load();
    tracing::info!(
        "[auth] login_start dashboard={} redirect={}",
        cfg.dashboard_base,
        cfg.redirect_uri
    );

    let verifier = random_url_safe(64);
    let challenge = pkce_challenge(&verifier);
    let state = random_url_safe(24);

    // Build URL pointing at the dashboard's consent page. The frontend
    // forwards the params to /api/auth/desktop/authorize after the user
    // signs in (cookie-bearing).
    let auth_url = format!(
        "{base}/auth/desktop?state={state}&code_challenge={challenge}\
         &code_challenge_method=S256&redirect_uri={redirect}",
        base = cfg.dashboard_base.trim_end_matches('/'),
        state = state,
        challenge = challenge,
        redirect =
            url::form_urlencoded::byte_serialize(cfg.redirect_uri.as_bytes()).collect::<String>(),
    );

    let entry = Pending {
        state: state.clone(),
        verifier,
        created_at: std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.as_secs())
            .unwrap_or(0),
    };
    PENDING
        .lock()
        .map_err(|e| e.to_string())?
        .push(entry.clone());
    // Mirror to disk so a deep-link callback that spawns a fresh process
    // can still complete the exchange.
    if let Err(e) = persist_pending(&entry) {
        tracing::warn!("[auth] persist_pending failed: {e}");
    }

    Ok(StartResponse { state, auth_url })
}

#[derive(Deserialize)]
struct TokenResponse {
    access_token: String,
    refresh_token: Option<String>,
}

#[tauri::command]
pub async fn login_complete(code: String, state: String) -> Result<(), String> {
    let cfg = AppConfig::load();
    tracing::info!(
        "[auth] login_complete code_len={} state_len={}",
        code.len(),
        state.len()
    );

    let verifier = {
        let mut pending = PENDING.lock().map_err(|e| e.to_string())?;
        if let Some(idx) = pending.iter().position(|p| p.state == state) {
            pending.remove(idx).verifier
        } else {
            drop(pending);
            tracing::info!("[auth] state not in memory, checking persisted pending.json");
            // Fall back to the on-disk mirror (set by login_start). This
            // catches the deep-link-spawns-a-fresh-process case on Linux.
            let p = read_pending(&state)?;
            let _ = clear_pending(&state); // one-shot
            p.verifier
        }
    };

    let url = format!(
        "{}/api/auth/desktop/token",
        cfg.api_base.trim_end_matches('/')
    );
    let resp: TokenResponse = reqwest::Client::new()
        .post(&url)
        .json(&serde_json::json!({
            "code": code,
            "code_verifier": verifier,
            "redirect_uri": cfg.redirect_uri,
        }))
        .send()
        .await
        .map_err(|e| format!("token exchange: {e}"))?
        .error_for_status()
        .map_err(|e| format!("token endpoint: {e}"))?
        .json()
        .await
        .map_err(|e| format!("token parse: {e}"))?;

    tracing::info!(
        "[auth] tokens received, storing access_len={}",
        resp.access_token.len()
    );
    match store_token(KEYRING_ACCESS_KEY, &resp.access_token) {
        Ok(_) => tracing::info!("[auth] access_token stored"),
        Err(e) => tracing::error!("[auth] access_token store failed: {e}"),
    }
    if let Some(rt) = resp.refresh_token {
        match store_token(KEYRING_REFRESH_KEY, &rt) {
            Ok(_) => tracing::info!("[auth] refresh_token stored"),
            Err(e) => tracing::error!("[auth] refresh_token store failed: {e}"),
        }
    }
    // Verify we can read it back immediately — surfaces keyring backend
    // issues (locked Secret Service, missing kwallet, etc.) right at the
    // login step rather than the next API call.
    match read_token(KEYRING_ACCESS_KEY) {
        Ok(t) => tracing::info!("[auth] keyring round-trip ok, read_len={}", t.len()),
        Err(e) => tracing::error!("[auth] keyring round-trip FAILED: {e}"),
    }
    Ok(())
}

/// Refresh the access token using the stored refresh token via Oklavier's
/// existing /api/auth/refresh endpoint (same one the web frontend uses).
/// Returns the new access token; caller should retry their failed request
/// once. On any error caller surfaces a 401 and the UI prompts re-login.
pub(crate) async fn refresh_access_token() -> Result<String, String> {
    let cfg = AppConfig::load();
    let refresh = read_token(KEYRING_REFRESH_KEY).map_err(|_| "no refresh token".to_string())?;

    let url = format!(
        "{}/api/auth/desktop/refresh",
        cfg.api_base.trim_end_matches('/')
    );
    let resp: TokenResponse = reqwest::Client::new()
        .post(&url)
        .json(&serde_json::json!({ "refresh_token": refresh }))
        .send()
        .await
        .map_err(|e| format!("refresh: {e}"))?
        .error_for_status()
        .map_err(|e| format!("refresh: {e}"))?
        .json()
        .await
        .map_err(|e| format!("refresh parse: {e}"))?;

    store_token(KEYRING_ACCESS_KEY, &resp.access_token)?;
    if let Some(rt) = resp.refresh_token {
        store_token(KEYRING_REFRESH_KEY, &rt)?;
    }
    Ok(resp.access_token)
}

#[tauri::command]
pub fn logout() -> Result<(), String> {
    let _ = clear_token(KEYRING_ACCESS_KEY);
    let _ = clear_token(KEYRING_REFRESH_KEY);
    Ok(())
}

#[tauri::command]
pub fn current_token() -> Option<String> {
    match read_token(KEYRING_ACCESS_KEY) {
        Ok(t) => {
            tracing::info!("[auth] current_token: present (len={})", t.len());
            Some(t)
        }
        Err(e) => {
            tracing::warn!("[auth] current_token: NOT present ({e})");
            None
        }
    }
}

// --- Token persistence ---
//
// We tried `keyring v3` first but on Linux the default Secret Service
// backend round-trip is unreliable: set_password() reports success but
// the very next get_password() returns "no matching entry". Repro on
// fresh Ubuntu 24.04 + gnome-keyring sessions, so it's not a one-off.
//
// Fall back to a per-user file at $XDG_DATA_HOME/oklavier-desktop/tokens.json
// (mode 0600). Threat model: anyone with read access to the user's home
// dir can already exfiltrate browser cookies, sshkeys, .git-credentials,
// etc. — the access token (30 min TTL) is not a worthwhile escalation
// target compared to what's already there. Long-term we'd switch to
// the OS keystore where it actually works (Windows Credential Manager
// has no such issue), but for the MVP the file backend is fine.

use std::fs;
use std::path::PathBuf;

fn tokens_path() -> Result<PathBuf, String> {
    let mut p = dirs::data_local_dir().ok_or_else(|| "no XDG_DATA_HOME".to_string())?;
    p.push("oklavier-desktop");
    fs::create_dir_all(&p).map_err(|e| format!("mkdir tokens: {e}"))?;
    p.push("tokens.json");
    Ok(p)
}

fn load_tokens() -> serde_json::Map<String, serde_json::Value> {
    let Ok(p) = tokens_path() else {
        return Default::default();
    };
    let Ok(data) = fs::read_to_string(&p) else {
        return Default::default();
    };
    serde_json::from_str(&data).unwrap_or_default()
}

fn save_tokens(m: &serde_json::Map<String, serde_json::Value>) -> Result<(), String> {
    let p = tokens_path()?;
    let data = serde_json::to_string(m).map_err(|e| e.to_string())?;
    fs::write(&p, data).map_err(|e| format!("write tokens: {e}"))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(&p, fs::Permissions::from_mode(0o600));
    }
    Ok(())
}

// --- Pending PKCE persistence ---
//
// Mirrors the in-memory PENDING vec to a small JSON file so the verifier
// survives the deep-link callback spawning a fresh process.

fn pending_path() -> Result<PathBuf, String> {
    let mut p = dirs::data_local_dir().ok_or_else(|| "no XDG_DATA_HOME".to_string())?;
    p.push("oklavier-desktop");
    fs::create_dir_all(&p).map_err(|e| format!("mkdir: {e}"))?;
    p.push("pending.json");
    Ok(p)
}

fn load_pending_all() -> Vec<Pending> {
    let Ok(p) = pending_path() else { return vec![] };
    let Ok(data) = fs::read_to_string(&p) else {
        return vec![];
    };
    let entries: Vec<Pending> = serde_json::from_str(&data).unwrap_or_default();
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_secs())
        .unwrap_or(0);
    entries
        .into_iter()
        .filter(|e| now.saturating_sub(e.created_at) < PENDING_TTL_SECS)
        .collect()
}

fn save_pending_all(entries: &[Pending]) -> Result<(), String> {
    let p = pending_path()?;
    let data = serde_json::to_string(entries).map_err(|e| e.to_string())?;
    fs::write(&p, data).map_err(|e| format!("write pending: {e}"))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(&p, fs::Permissions::from_mode(0o600));
    }
    Ok(())
}

fn persist_pending(entry: &Pending) -> Result<(), String> {
    let mut all = load_pending_all();
    // Replace any prior entry with the same state (idempotent retries).
    all.retain(|e| e.state != entry.state);
    all.push(entry.clone());
    save_pending_all(&all)
}

fn read_pending(state: &str) -> Result<Pending, String> {
    load_pending_all()
        .into_iter()
        .find(|e| e.state == state)
        .ok_or_else(|| "unknown state — restart login".to_string())
}

fn clear_pending(state: &str) -> Result<(), String> {
    let mut all = load_pending_all();
    all.retain(|e| e.state != state);
    save_pending_all(&all)
}

// --- Token persistence ---

fn store_token(key: &str, value: &str) -> Result<(), String> {
    let mut m = load_tokens();
    m.insert(
        key.to_string(),
        serde_json::Value::String(value.to_string()),
    );
    save_tokens(&m)
}

pub(crate) fn read_token(key: &str) -> Result<String, String> {
    let m = load_tokens();
    m.get(key)
        .and_then(|v| v.as_str())
        .filter(|s| !s.is_empty())
        .map(|s| s.to_string())
        .ok_or_else(|| format!("no {key} stored"))
}

fn clear_token(key: &str) -> Result<(), String> {
    let mut m = load_tokens();
    m.remove(key);
    save_tokens(&m)
}

// --- PKCE helpers ---

fn random_url_safe(n: usize) -> String {
    let mut bytes = vec![0u8; n];
    rand::thread_rng().fill_bytes(&mut bytes);
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(bytes)
}

fn pkce_challenge(verifier: &str) -> String {
    let mut h = Sha256::new();
    h.update(verifier.as_bytes());
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(h.finalize())
}
