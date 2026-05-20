//! App configuration. Values are read from OS environment at first launch,
//! then frozen for the lifetime of the process.
//!
//! Operators publishing their own Oklavier Desktop installer should bake
//! their hostnames at build time via env vars, or ship a small config
//! file alongside the MSI. None of the placeholders here are real
//! deployment hostnames.

use serde::Serialize;

#[derive(Clone, Debug, Serialize)]
pub struct AppConfig {
    /// Base URL of the operator's Oklavier API (no trailing slash).
    pub api_base: String,
    /// Base URL of the OIDC issuer (Keycloak realm root).
    pub oidc_issuer: String,
    /// OIDC client_id for the desktop app (public, PKCE only).
    pub oidc_client_id: String,
    /// Redirect URI the OIDC server bounces to. MUST be registered on
    /// the OIDC client. Uses the custom oklavier:// scheme so the OS
    /// hands the callback back to this process via tauri-plugin-deep-link.
    pub oidc_redirect_uri: String,
}

impl AppConfig {
    pub fn load() -> Self {
        AppConfig {
            api_base: env_or("OKLAVIER_API_BASE", "https://api.example.com"),
            oidc_issuer: env_or(
                "OKLAVIER_OIDC_ISSUER",
                "https://sso.example.com/realms/oklavier",
            ),
            oidc_client_id: env_or("OKLAVIER_OIDC_CLIENT_ID", "oklavier-desktop"),
            oidc_redirect_uri: env_or("OKLAVIER_OIDC_REDIRECT", "oklavier://auth-callback"),
        }
    }
}

fn env_or(key: &str, default: &str) -> String {
    std::env::var(key).unwrap_or_else(|_| default.to_string())
}
