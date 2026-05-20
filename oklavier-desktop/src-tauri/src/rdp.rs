//! Spawn the platform's native RDP client with a freshly-fetched .rdp
//! file. We never embed an RDP rendering view inside Tauri itself —
//! letting mstsc / Microsoft Remote Desktop / xfreerdp render the
//! session is what unlocks smart cards, full USB, multi-monitor, etc.
//!
//! Cleanup of the temp .rdp file happens 60 s after spawn — the client
//! has long since read + parsed it by then, and leaving it on disk longer
//! is a credential-leak risk (the gateway token + VM password are inside).

use std::fs;
use std::path::PathBuf;
use std::time::Duration;

use crate::api;

/// Fetch the .rdp for `session_id`, write it to a temp file, and spawn
/// the matching RDP client. Returns the path of the temp file so the
/// frontend can show it in error toasts.
#[tauri::command]
pub async fn open_session(session_id: String) -> Result<String, String> {
    let body = api::fetch_rdp(&session_id).await?;
    let path = write_temp_rdp(&session_id, &body)?;
    spawn_rdp_client(&path)?;
    schedule_cleanup(path.clone());
    Ok(path.to_string_lossy().into_owned())
}

fn write_temp_rdp(session_id: &str, body: &str) -> Result<PathBuf, String> {
    // Use the OS temp dir under our own subdirectory so we can purge
    // stragglers (older crashed mstsc instances leave files behind).
    let mut dir = std::env::temp_dir();
    dir.push("oklavier-desktop");
    fs::create_dir_all(&dir).map_err(|e| format!("mkdir tmp: {e}"))?;

    let mut path = dir;
    path.push(format!("session-{session_id}.rdp"));
    fs::write(&path, body).map_err(|e| format!("write rdp: {e}"))?;

    // Best-effort chmod 600 so other users on the machine can't read
    // the embedded gateway token.
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(&path, fs::Permissions::from_mode(0o600));
    }

    Ok(path)
}

#[cfg(target_os = "windows")]
fn spawn_rdp_client(path: &PathBuf) -> Result<(), String> {
    // mstsc.exe is in C:\Windows\System32 on every supported Windows
    // version. Using the full path avoids accidental PATH hijacks.
    let mut mstsc =
        PathBuf::from(std::env::var("SystemRoot").unwrap_or_else(|_| "C:\\Windows".into()));
    mstsc.push("System32");
    mstsc.push("mstsc.exe");
    std::process::Command::new(mstsc)
        .arg(path)
        .spawn()
        .map(|_| ())
        .map_err(|e| format!("spawn mstsc: {e}"))
}

#[cfg(target_os = "macos")]
fn spawn_rdp_client(path: &PathBuf) -> Result<(), String> {
    // `open <file>.rdp` dispatches to whichever app the user has set
    // as the default for .rdp — typically "Microsoft Remote Desktop"
    // from the App Store.
    std::process::Command::new("/usr/bin/open")
        .arg(path)
        .spawn()
        .map(|_| ())
        .map_err(|e| format!("spawn open: {e}"))
}

#[cfg(target_os = "linux")]
fn spawn_rdp_client(path: &PathBuf) -> Result<(), String> {
    // xfreerdp accepts `/load:<file>` to read a .rdp file. wlfreerdp
    // works the same way under Wayland. Fall through if neither is in
    // PATH so the frontend can show a "please install xfreerdp" hint.
    for bin in ["xfreerdp", "wlfreerdp", "xfreerdp3"] {
        if std::process::Command::new(bin)
            .arg(format!("/load:{}", path.display()))
            .spawn()
            .is_ok()
        {
            return Ok(());
        }
    }
    Err("no RDP client found (install xfreerdp)".into())
}

fn schedule_cleanup(path: PathBuf) {
    std::thread::spawn(move || {
        std::thread::sleep(Duration::from_secs(60));
        let _ = fs::remove_file(&path);
    });
}
