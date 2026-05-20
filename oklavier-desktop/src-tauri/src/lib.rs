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

use tauri::Manager;

#[tauri::command]
fn app_config() -> config::AppConfig {
    config::AppConfig::load()
}

pub fn run() {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env()
                .unwrap_or_else(|_| "oklavier_desktop_lib=debug,warn".into()),
        )
        .init();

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
            auth::login_start,
            auth::login_complete,
            auth::logout,
            auth::current_token,
            api::list_workspaces,
            api::list_sessions,
            api::create_session,
            api::destroy_session,
            rdp::open_session,
        ])
        .run(tauri::generate_context!())
        .expect("error while running tauri application");
}
