//! App configuration. Values are read from OS environment at first launch,
//! then frozen for the lifetime of the process.
//!
//! Operators publishing their own Oklavier Desktop installer should bake
//! their hostnames at build time via env vars, or ship a small config
//! file alongside the MSI. None of the placeholders here are real
//! deployment hostnames.
//!
//! Auth model: the desktop client uses Oklavier's *own* OAuth broker
//! (POST /api/auth/desktop/token), not Keycloak directly. The dashboard
//! at `dashboard_base` already proxies Keycloak SSO through cookies; the
//! desktop reuses that session to mint a code, then exchanges it. There
//! is no Keycloak client to register for the desktop binary.

use serde::Serialize;

#[derive(Clone, Debug, Serialize)]
pub struct AppConfig {
    /// Base URL of the operator's Oklavier API (no trailing slash).
    pub api_base: String,
    /// Base URL of the operator's dashboard (where /auth/desktop lives).
    /// Typically the same host as the API in single-deployment setups
    /// but exposed for split frontends.
    pub dashboard_base: String,
    /// Redirect URI for the deep-link callback. Must start with
    /// `oklavier://` and match what the OS registers for the installer.
    pub redirect_uri: String,
}

impl AppConfig {
    pub fn load() -> Self {
        // If only OKLAVIER_BASE is set, use it for both api and dashboard
        // — the most common single-deployment case. Operators with split
        // hosts override individually.
        let base = env_or("OKLAVIER_BASE", "https://oklavier.example.com");
        AppConfig {
            api_base: env_or("OKLAVIER_API_BASE", &base),
            dashboard_base: env_or("OKLAVIER_DASHBOARD_BASE", &base),
            redirect_uri: env_or("OKLAVIER_REDIRECT_URI", "oklavier://auth-callback"),
        }
    }
}

fn env_or(key: &str, default: &str) -> String {
    std::env::var(key).unwrap_or_else(|_| default.to_string())
}
