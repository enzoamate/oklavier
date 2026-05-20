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

/// Internal helper: one shot of an authenticated request. Returns the
/// raw response so callers can react on 401 (refresh + retry).
async fn send_with_token(
    method: reqwest::Method,
    path: &str,
    body: Option<&Value>,
    token: &str,
) -> Result<reqwest::Response, String> {
    let cfg = AppConfig::load();
    let url = format!("{}{}", cfg.api_base, path);
    let mut req = reqwest::Client::new().request(method, &url).bearer_auth(token);
    if let Some(b) = body {
        req = req.json(b);
    }
    req.send().await.map_err(|e| format!("{path}: {e}"))
}

/// Authenticated request with one-shot refresh-on-401. If the stored
/// access token returns 401, we ask Keycloak to mint a new one from the
/// refresh token, persist the rotated pair, and retry the request
/// once. Any subsequent 401 surfaces the error so the UI can log out.
async fn authed<T: for<'de> Deserialize<'de>>(
    method: reqwest::Method,
    path: &str,
    body: Option<Value>,
) -> Result<T, String> {
    let mut token = auth::read_token("access_token")
        .map_err(|_| "not logged in".to_string())?;

    for attempt in 0..2 {
        let resp = send_with_token(method.clone(), path, body.as_ref(), &token).await?;
        if resp.status() == reqwest::StatusCode::UNAUTHORIZED && attempt == 0 {
            token = auth::refresh_access_token().await?;
            continue;
        }
        return resp
            .error_for_status()
            .map_err(|e| format!("{path}: {e}"))?
            .json::<T>()
            .await
            .map_err(|e| format!("{path} parse: {e}"));
    }
    Err(format!("{path}: 401 after refresh"))
}

async fn get<T: for<'de> Deserialize<'de>>(path: &str) -> Result<T, String> {
    authed(reqwest::Method::GET, path, None).await
}

async fn post<T: for<'de> Deserialize<'de>>(path: &str, body: Value) -> Result<T, String> {
    authed(reqwest::Method::POST, path, Some(body)).await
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

#[derive(Deserialize)]
struct AckResp {
    #[serde(default)]
    #[allow(dead_code)]
    status: String,
}

#[tauri::command]
pub async fn destroy_session(session_id: String) -> Result<(), String> {
    let _: AckResp = post(
        "/api/sessions",
        serde_json::json!({
            "action": "destroy",
            "session_id": session_id,
        }),
    )
    .await?;
    Ok(())
}

/// Fetches the .rdp file for an active session as raw text (not JSON).
/// Uses the same refresh-on-401 flow as the JSON helpers, just keeps the
/// body as a string.
pub async fn fetch_rdp(session_id: &str) -> Result<String, String> {
    let path = format!("/api/sessions/{session_id}/rdp");
    let mut token = auth::read_token("access_token")
        .map_err(|_| "not logged in".to_string())?;

    for attempt in 0..2 {
        let resp = send_with_token(reqwest::Method::GET, &path, None, &token).await?;
        if resp.status() == reqwest::StatusCode::UNAUTHORIZED && attempt == 0 {
            token = auth::refresh_access_token().await?;
            continue;
        }
        return resp
            .error_for_status()
            .map_err(|e| format!("{path}: {e}"))?
            .text()
            .await
            .map_err(|e| format!("{path} body: {e}"));
    }
    Err(format!("{path}: 401 after refresh"))
}
