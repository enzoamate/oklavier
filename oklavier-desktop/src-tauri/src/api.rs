//! Thin Oklavier REST client. Re-uses the same endpoints the browser
//! dashboard already uses; the only addition is `GET /sessions/:id/rdp`
//! introduced for this client.

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::auth;
use crate::config::AppConfig;

#[derive(Serialize, Deserialize, Clone)]
pub struct Workspace {
    pub id: String,
    pub name: String,
    #[serde(default)]
    pub friendly_name: String,
    #[serde(default)]
    pub image_src: String,
    #[serde(default, flatten)]
    pub extra: serde_json::Map<String, Value>,
}

#[derive(Serialize, Deserialize, Clone)]
pub struct Session {
    pub session_id: String,
    #[serde(default)]
    pub operational_status: String,
    #[serde(default)]
    pub container_ip: String,
    #[serde(default, flatten)]
    pub extra: serde_json::Map<String, Value>,
}

/// Authenticated GET; returns the body parsed as T.
async fn get<T: for<'de> Deserialize<'de>>(path: &str) -> Result<T, String> {
    let cfg = AppConfig::load();
    let token = auth::read_token("access_token")
        .map_err(|_| "not logged in".to_string())?;
    let url = format!("{}{}", cfg.api_base, path);
    reqwest::Client::new()
        .get(&url)
        .bearer_auth(token)
        .send()
        .await
        .map_err(|e| format!("GET {path}: {e}"))?
        .error_for_status()
        .map_err(|e| format!("GET {path}: {e}"))?
        .json::<T>()
        .await
        .map_err(|e| format!("GET {path} parse: {e}"))
}

async fn post<T: for<'de> Deserialize<'de>>(path: &str, body: Value) -> Result<T, String> {
    let cfg = AppConfig::load();
    let token = auth::read_token("access_token")
        .map_err(|_| "not logged in".to_string())?;
    let url = format!("{}{}", cfg.api_base, path);
    reqwest::Client::new()
        .post(&url)
        .bearer_auth(token)
        .json(&body)
        .send()
        .await
        .map_err(|e| format!("POST {path}: {e}"))?
        .error_for_status()
        .map_err(|e| format!("POST {path}: {e}"))?
        .json::<T>()
        .await
        .map_err(|e| format!("POST {path} parse: {e}"))
}

#[derive(Deserialize)]
struct WorkspacesResp {
    workspaces: Vec<Workspace>,
}

#[tauri::command]
pub async fn list_workspaces() -> Result<Vec<Workspace>, String> {
    let r: WorkspacesResp = get("/api/workspaces").await?;
    Ok(r.workspaces)
}

#[derive(Deserialize)]
struct SessionsResp {
    sessions: Vec<Session>,
}

#[tauri::command]
pub async fn list_sessions() -> Result<Vec<Session>, String> {
    let r: SessionsResp = get("/api/sessions").await?;
    Ok(r.sessions)
}

#[tauri::command]
pub async fn create_session(workspace_id: String) -> Result<Session, String> {
    post::<Session>(
        "/api/sessions",
        serde_json::json!({ "workspace_id": workspace_id }),
    )
    .await
}

#[tauri::command]
pub async fn destroy_session(session_id: String) -> Result<(), String> {
    let cfg = AppConfig::load();
    let token = auth::read_token("access_token")
        .map_err(|_| "not logged in".to_string())?;
    let url = format!("{}/api/sessions", cfg.api_base);
    reqwest::Client::new()
        .post(&url)
        .bearer_auth(token)
        .json(&serde_json::json!({
            "action": "destroy",
            "session_id": session_id,
        }))
        .send()
        .await
        .map_err(|e| e.to_string())?
        .error_for_status()
        .map_err(|e| e.to_string())?;
    Ok(())
}

/// Fetches the .rdp file for an active session. The body is the raw
/// file contents (mstsc-compatible); caller writes it to a temp file
/// and spawns the platform RDP client. Used by `rdp::open_session`.
pub async fn fetch_rdp(session_id: &str) -> Result<String, String> {
    let cfg = AppConfig::load();
    let token = auth::read_token("access_token")
        .map_err(|_| "not logged in".to_string())?;
    let url = format!("{}/api/sessions/{}/rdp", cfg.api_base, session_id);
    let bytes = reqwest::Client::new()
        .get(&url)
        .bearer_auth(token)
        .send()
        .await
        .map_err(|e| format!("GET rdp: {e}"))?
        .error_for_status()
        .map_err(|e| format!("GET rdp: {e}"))?
        .text()
        .await
        .map_err(|e| format!("GET rdp body: {e}"))?;
    Ok(bytes)
}
