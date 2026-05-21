//! App configuration. Resolution order on every load:
//!
//!   1. `OKLAVIER_BASE` env var (developer overrides; never persisted)
//!   2. `~/.local/share/oklavier-desktop/config.json` (set by the user
//!      via the first-launch Setup screen)
//!   3. Empty — triggers the Setup screen in the UI
//!
//! Auth model: the desktop client uses Oklavier's *own* OAuth broker
//! (POST /api/auth/desktop/token), not Keycloak directly. The dashboard
//! at `dashboard_base` already proxies Keycloak SSO through cookies; the
//! desktop reuses that session to mint a code, then exchanges it. There
//! is no Keycloak client to register for the desktop binary.

use serde::{Deserialize, Serialize};
use std::fs;
use std::path::PathBuf;

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct AppConfig {
    /// Base URL of the operator's Oklavier deployment (no trailing slash).
    /// Doubles as both the API root and the dashboard root in single-host
    /// deployments. Empty when the user has not completed Setup yet.
    pub api_base: String,
    #[serde(default = "default_dashboard_base")]
    pub dashboard_base: String,
    #[serde(default = "default_redirect_uri")]
    pub redirect_uri: String,
}

fn default_dashboard_base() -> String {
    String::new()
}
fn default_redirect_uri() -> String {
    "oklavier://auth-callback".to_string()
}

fn config_path() -> Option<PathBuf> {
    let mut p = dirs::data_local_dir()?;
    p.push("oklavier-desktop");
    fs::create_dir_all(&p).ok()?;
    p.push("config.json");
    Some(p)
}

impl AppConfig {
    pub fn load() -> Self {
        // Env override wins (dev / enterprise pre-config).
        let env_base = std::env::var("OKLAVIER_BASE")
            .ok()
            .filter(|s| !s.is_empty());
        if let Some(base) = env_base {
            return Self::from_base(&base);
        }
        // Otherwise read the persisted file.
        if let Some(path) = config_path() {
            if let Ok(body) = fs::read_to_string(&path) {
                if let Ok(mut cfg) = serde_json::from_str::<AppConfig>(&body) {
                    if cfg.dashboard_base.is_empty() {
                        cfg.dashboard_base = cfg.api_base.clone();
                    }
                    if cfg.redirect_uri.is_empty() {
                        cfg.redirect_uri = default_redirect_uri();
                    }
                    return cfg;
                }
            }
        }
        // Nothing persisted, no env — UI will show the Setup screen.
        AppConfig {
            api_base: String::new(),
            dashboard_base: String::new(),
            redirect_uri: default_redirect_uri(),
        }
    }

    fn from_base(base: &str) -> Self {
        let base = base.trim_end_matches('/').to_string();
        AppConfig {
            api_base: base.clone(),
            dashboard_base: base,
            redirect_uri: default_redirect_uri(),
        }
    }

    /// Persist a freshly-entered base URL from the Setup screen. Returns
    /// the normalized config so the JS side can refresh its view.
    pub fn save_base(base: &str) -> Result<Self, String> {
        let trimmed = base.trim().trim_end_matches('/');
        if trimmed.is_empty() {
            return Err("URL vide".into());
        }
        if !trimmed.starts_with("https://") && !trimmed.starts_with("http://") {
            return Err("L'URL doit commencer par https://".into());
        }
        let cfg = Self::from_base(trimmed);
        let path = config_path().ok_or_else(|| "data dir indisponible".to_string())?;
        let json = serde_json::to_string_pretty(&cfg).map_err(|e| e.to_string())?;
        fs::write(&path, json).map_err(|e| format!("write config: {e}"))?;
        // Best-effort chmod 600 — the file holds nothing secret today but
        // keeping it user-only is the right default for future extensions.
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = fs::set_permissions(&path, fs::Permissions::from_mode(0o600));
        }
        Ok(cfg)
    }

    /// True when the user still has to enter the Oklavier URL (no env
    /// override, no persisted config). The boot flow uses this to decide
    /// whether to show the Setup screen.
    pub fn needs_setup(&self) -> bool {
        self.api_base.is_empty()
    }
}
