//! Auto-update wiring built on `tauri-plugin-updater`.
//!
//! Design: the manifest URL is NOT baked into the binary because each
//! operator (oklavier.notaires-X.com, oklavier.bank-Y.fr, …) ships its
//! own release cadence. Instead we override the updater endpoint at
//! runtime with `{api_base}/api/desktop/update.json`, where `api_base`
//! comes from the user's Setup screen entry (config.json).
//!
//! The Go API behind that endpoint proxies the operator's pinned
//! desktop release manifest (Tauri-format JSON with Ed25519 signatures
//! per platform), so:
//!   - Operator does `helm upgrade --set desktop.version=0.2.0`
//!   - All connected clients see the new manifest on next startup
//!   - They prompt the user, download the signed installer, install.
//!
//! Signature verification: the public Ed25519 key sits in tauri.conf.json
//! under `plugins.updater.pubkey`. Tauri-plugin-updater refuses any
//! installer whose minisign signature doesn't verify against that key.
//! The private half lives only in GitHub Actions secrets, signed at
//! release time.

use tauri::AppHandle;
use tauri_plugin_updater::UpdaterExt;

#[derive(serde::Serialize)]
pub struct UpdateInfo {
    pub version: String,
    pub current: String,
    pub notes: Option<String>,
}

/// Resolve the per-operator manifest URL from the user's persisted
/// AppConfig. Returns an empty `Ok(None)` when no operator is configured
/// yet (Setup screen hasn't been completed) — that's not an error.
fn manifest_endpoint() -> Result<Option<String>, String> {
    let cfg = crate::config::AppConfig::load();
    if cfg.api_base.is_empty() {
        return Ok(None);
    }
    Ok(Some(format!(
        "{}/api/desktop/update.json",
        cfg.api_base.trim_end_matches('/')
    )))
}

/// Probe the operator's manifest. Returns the new version metadata when
/// an update is available, or `None` when the client is already on the
/// pinned version.
#[tauri::command]
pub async fn check_for_update(app: AppHandle) -> Result<Option<UpdateInfo>, String> {
    let Some(endpoint) = manifest_endpoint()? else {
        return Ok(None);
    };
    let url = endpoint
        .parse::<url::Url>()
        .map_err(|e| format!("bad manifest url: {e}"))?;
    let updater = app
        .updater_builder()
        .endpoints(vec![url])
        .map_err(|e| format!("updater build: {e}"))?
        .build()
        .map_err(|e| format!("updater build: {e}"))?;

    match updater.check().await {
        Ok(Some(u)) => Ok(Some(UpdateInfo {
            version: u.version.clone(),
            current: u.current_version.clone(),
            notes: u.body.clone(),
        })),
        Ok(None) => Ok(None),
        Err(e) => Err(format!("update check: {e}")),
    }
}

/// Download + verify + install. The user clicked "Mettre à jour" in the
/// JS modal after `check_for_update` reported availability. Re-checks
/// the manifest one more time before installing in case the operator
/// rolled back the helm value in the meantime.
#[tauri::command]
pub async fn install_update(app: AppHandle) -> Result<(), String> {
    let Some(endpoint) = manifest_endpoint()? else {
        return Err("aucune URL Oklavier configurée".into());
    };
    let url = endpoint
        .parse::<url::Url>()
        .map_err(|e| format!("bad manifest url: {e}"))?;
    let updater = app
        .updater_builder()
        .endpoints(vec![url])
        .map_err(|e| format!("updater build: {e}"))?
        .build()
        .map_err(|e| format!("updater build: {e}"))?;
    if let Some(update) = updater.check().await.map_err(|e| format!("recheck: {e}"))? {
        // The closures are progress + finished callbacks. We don't surface
        // bytes-downloaded UI yet (the modal shows a spinner) so they're
        // no-ops.
        update
            .download_and_install(|_chunk, _total| {}, || {})
            .await
            .map_err(|e| format!("install: {e}"))?;
        // Tauri re-launches the app from the new binary automatically on
        // Windows; on Linux/macOS we ask the runtime to restart.
        app.restart();
    }
    Ok(())
}
