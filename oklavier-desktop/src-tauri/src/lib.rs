//! Oklavier Desktop — Tauri app library entry point.
//!
//! Wires the OIDC PKCE login flow, the workspace API client and the RDP
//! launcher into Tauri commands the JS frontend can invoke. The frontend
//! is just a thin UI shell: every privileged operation (token storage,
//! spawning mstsc, fetching the .rdp file) goes through these commands.

mod api;
mod auth;
mod config;
mod rdp;
mod update;

use tauri::Manager;

#[tauri::command]
fn app_config() -> config::AppConfig {
    config::AppConfig::load()
}

/// Persist the Oklavier base URL the user enters on the Setup screen.
/// Validation: must be a non-empty https:// (or http:// for dev) URL.
/// Returns the normalized config so the JS view can swap to the login
/// screen without re-fetching.
#[tauri::command]
fn setup_base(base: String) -> Result<config::AppConfig, String> {
    config::AppConfig::save_base(&base)
}

/// Bridge JS console errors into Rust tracing so we can read them in
/// /tmp/okd.log without poking at the webview devtools.
#[tauri::command]
fn client_log(level: String, msg: String) {
    match level.as_str() {
        "error" => tracing::error!("[js] {msg}"),
        "warn" => tracing::warn!("[js] {msg}"),
        _ => tracing::info!("[js] {msg}"),
    }
}

pub fn run() {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env()
                .unwrap_or_else(|_| "oklavier_desktop_lib=info,warn".into()),
        )
        .with_target(true)
        .init();
    tracing::info!("[boot] oklavier-desktop starting");
    tracing::info!(
        "[boot] DBUS_SESSION_BUS_ADDRESS={:?}",
        std::env::var("DBUS_SESSION_BUS_ADDRESS").ok()
    );

    tauri::Builder::default()
        // single-instance MUST be the first plugin. When a 2nd launch
        // happens (e.g. user clicks oklavier:// from a browser), this
        // callback fires in the running process instead of spawning a
        // duplicate window. Required for the OIDC deep-link callback to
        // come home to the right process.
        .plugin(tauri_plugin_single_instance::init(|app, _argv, _cwd| {
            let _ = app
                .get_webview_window("main")
                .and_then(|w| w.set_focus().ok());
        }))
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_store::Builder::new().build())
        .plugin(tauri_plugin_deep_link::init())
        .plugin(tauri_plugin_updater::Builder::new().build())
        .setup(|app| {
            // Deep-link callbacks (oklavier://auth-callback?...) land here
            // on Linux/macOS. Windows registers the scheme through the MSI
            // installer's HKCR\oklavier key; tauri-plugin-deep-link routes
            // it back into this listener on subsequent app launches via the
            // single-instance plugin (added in a later iteration).
            #[cfg(any(target_os = "linux", all(debug_assertions, windows)))]
            {
                use tauri_plugin_deep_link::DeepLinkExt;
                let _ = app.deep_link().register_all();
            }
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            app_config,
            setup_base,
            client_log,
            auth::login_start,
            auth::login_complete,
            auth::logout,
            auth::current_token,
            api::list_workspaces,
            api::list_sessions,
            api::create_session,
            api::destroy_session,
            api::list_favorites,
            api::toggle_favorite,
            rdp::open_session,
            update::check_for_update,
            update::install_update,
        ])
        .run(tauri::generate_context!())
        .expect("error while running tauri application");
}
