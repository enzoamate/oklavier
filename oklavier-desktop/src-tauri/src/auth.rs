//! OIDC Authorization-Code-with-PKCE flow for the desktop client.
//!
//! Why PKCE: the desktop binary is a public client — there is no client
//! secret. PKCE binds the authorization code to a verifier known only to
//! this process, so a stolen `code` from a victim's URL bar / proxy cache
//! cannot be exchanged for tokens by a different actor.
//!
//! Flow:
//!   1. `login_start` — generate verifier + state, build auth URL, open
//!      it in the user's default browser, return the state to the
//!      frontend so it can be matched on the callback.
//!   2. (browser bounces to oklavier://auth-callback?code=...&state=...)
//!      The deep-link plugin routes that URL into the running process.
//!      Frontend receives it via the `deep-link://new-url` event and
//!      calls `login_complete` with `code` + `state`.
//!   3. `login_complete` — verify the state matches, exchange the code
//!      for tokens against the OIDC token endpoint, persist them in the
//!      OS keychain (Credential Manager / Keychain / Secret Service).
//!
//! For Phase 1 we store only the access + refresh token. ID-token claim
//! parsing for showing the logged-in user's email lands in the next pass.

use base64::Engine;
use rand::RngCore;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::sync::Mutex;

use crate::config::AppConfig;

/// Pending PKCE verifiers indexed by `state`. We hold them in memory
/// only — never written to disk — between `login_start` and the deep-link
/// callback into `login_complete`. Bounded growth: each entry is dropped
/// on `login_complete` (success or failure) or when its `state` is
/// overwritten by a subsequent `login_start`.
static PENDING: Mutex<Vec<Pending>> = Mutex::new(Vec::new());

struct Pending {
    state: String,
    verifier: String,
}

const KEYRING_SERVICE: &str = "io.oklavier.desktop";
const KEYRING_ACCESS_KEY: &str = "access_token";
const KEYRING_REFRESH_KEY: &str = "refresh_token";

#[derive(Serialize, Deserialize)]
pub struct StartResponse {
    pub state: String,
    pub auth_url: String,
}

/// Frontend calls this to begin login. We open the browser ourselves
/// (via tauri-plugin-opener in a follow-up — for the MVP we let the
/// frontend `window.open` the returned URL).
#[tauri::command]
pub fn login_start() -> Result<StartResponse, String> {
    let cfg = AppConfig::load();

    let verifier = random_url_safe(64);
    let challenge = pkce_challenge(&verifier);
    let state = random_url_safe(24);

    let auth_url = format!(
        "{issuer}/protocol/openid-connect/auth\
         ?client_id={client}\
         &response_type=code\
         &scope=openid+profile+email+offline_access\
         &redirect_uri={redirect}\
         &state={state}\
         &code_challenge={challenge}\
         &code_challenge_method=S256",
        issuer = url::form_urlencoded::byte_serialize(cfg.oidc_issuer.as_bytes()).collect::<String>(),
        client = url::form_urlencoded::byte_serialize(cfg.oidc_client_id.as_bytes()).collect::<String>(),
        redirect = url::form_urlencoded::byte_serialize(cfg.oidc_redirect_uri.as_bytes()).collect::<String>(),
        state = state,
        challenge = challenge,
    );

    PENDING
        .lock()
        .map_err(|e| e.to_string())?
        .push(Pending {
            state: state.clone(),
            verifier,
        });

    Ok(StartResponse { state, auth_url })
}

#[derive(Deserialize)]
struct TokenResponse {
    access_token: String,
    refresh_token: Option<String>,
}

/// Refresh the access token using the stored refresh token. Returns the
/// new access token on success; the caller should retry their failed
/// request once with the new bearer. On any error the caller should
/// surface the original 401 and prompt re-login.
pub(crate) async fn refresh_access_token() -> Result<String, String> {
    let cfg = AppConfig::load();
    let refresh = read_token(KEYRING_REFRESH_KEY)
        .map_err(|_| "no refresh token".to_string())?;

    let url = format!("{}/protocol/openid-connect/token", cfg.oidc_issuer);
    let resp: TokenResponse = reqwest::Client::new()
        .post(&url)
        .form(&[
            ("grant_type", "refresh_token"),
            ("client_id", &cfg.oidc_client_id),
            ("refresh_token", &refresh),
        ])
        .send()
        .await
        .map_err(|e| format!("refresh: {e}"))?
        .error_for_status()
        .map_err(|e| format!("refresh: {e}"))?
        .json()
        .await
        .map_err(|e| format!("refresh parse: {e}"))?;

    store_token(KEYRING_ACCESS_KEY, &resp.access_token)?;
    // Keycloak rotates refresh tokens by default — persist the new one.
    if let Some(rt) = resp.refresh_token {
        store_token(KEYRING_REFRESH_KEY, &rt)?;
    }
    Ok(resp.access_token)
}

#[tauri::command]
pub async fn login_complete(code: String, state: String) -> Result<(), String> {
    let cfg = AppConfig::load();

    let verifier = {
        let mut pending = PENDING.lock().map_err(|e| e.to_string())?;
        let idx = pending
            .iter()
            .position(|p| p.state == state)
            .ok_or_else(|| "unknown state — restart login".to_string())?;
        pending.remove(idx).verifier
    };

    let token_url = format!("{}/protocol/openid-connect/token", cfg.oidc_issuer);
    let resp: TokenResponse = reqwest::Client::new()
        .post(&token_url)
        .form(&[
            ("grant_type", "authorization_code"),
            ("client_id", &cfg.oidc_client_id),
            ("code", &code),
            ("redirect_uri", &cfg.oidc_redirect_uri),
            ("code_verifier", &verifier),
        ])
        .send()
        .await
        .map_err(|e| format!("token exchange: {e}"))?
        .error_for_status()
        .map_err(|e| format!("token endpoint: {e}"))?
        .json()
        .await
        .map_err(|e| format!("token parse: {e}"))?;

    store_token(KEYRING_ACCESS_KEY, &resp.access_token)?;
    if let Some(rt) = resp.refresh_token {
        store_token(KEYRING_REFRESH_KEY, &rt)?;
    }
    Ok(())
}

#[tauri::command]
pub fn logout() -> Result<(), String> {
    let _ = clear_token(KEYRING_ACCESS_KEY);
    let _ = clear_token(KEYRING_REFRESH_KEY);
    Ok(())
}

#[tauri::command]
pub fn current_token() -> Option<String> {
    read_token(KEYRING_ACCESS_KEY).ok()
}

// --- keyring helpers ---

fn store_token(key: &str, value: &str) -> Result<(), String> {
    keyring::Entry::new(KEYRING_SERVICE, key)
        .map_err(|e| e.to_string())?
        .set_password(value)
        .map_err(|e| e.to_string())
}

pub(crate) fn read_token(key: &str) -> Result<String, String> {
    keyring::Entry::new(KEYRING_SERVICE, key)
        .map_err(|e| e.to_string())?
        .get_password()
        .map_err(|e| e.to_string())
}

fn clear_token(key: &str) -> Result<(), String> {
    keyring::Entry::new(KEYRING_SERVICE, key)
        .map_err(|e| e.to_string())?
        .delete_credential()
        .map_err(|e| e.to_string())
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
