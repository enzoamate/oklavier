//! Spawn the platform's native RDP client with a freshly-fetched .rdp
//! file. We never embed an RDP rendering view inside Tauri itself —
//! letting mstsc / Microsoft Remote Desktop / xfreerdp render the
//! session is what unlocks smart cards, full USB, multi-monitor, etc.
//!
//! Cleanup of the temp .rdp file happens 60 s after spawn — the client
//! has long since read + parsed it by then, and leaving it on disk longer
//! is a credential-leak risk (the gateway token + VM password are inside).

use std::fs;
use std::path::{Path, PathBuf};
use std::time::Duration;

use crate::api;

/// Credentials the frontend collects from the user before we hand off to
/// the native RDP client. Empty fields are treated as "not provided" —
/// xfreerdp will then prompt on stdin (which never resolves because we
/// spawn detached) or, on mstsc, surface the Windows credentials dialog.
#[derive(serde::Deserialize, Default)]
pub struct RdpCredentials {
    #[serde(default)]
    pub username: String,
    #[serde(default)]
    pub password: String,
    #[serde(default)]
    pub domain: String,
}

/// Fetch the .rdp for `session_id`, write it to a temp file, and spawn
/// the matching RDP client. Returns the path of the temp file so the
/// frontend can show it in error toasts.
#[tauri::command]
pub async fn open_session(
    session_id: String,
    creds: Option<RdpCredentials>,
) -> Result<String, String> {
    // The Windows arm reassigns `body` after DPAPI-injecting creds; the
    // Linux/macOS arms leave it untouched. The `mut` is therefore unused
    // on non-Windows targets and clippy with `-D warnings` rejects that.
    #[cfg_attr(not(target_os = "windows"), allow(unused_mut))]
    let mut body = api::fetch_rdp(&session_id).await?;
    // On Windows we additionally inject the user's credentials into the
    // .rdp file itself — DPAPI-encrypted for the password — so mstsc
    // opens the session straight away instead of re-prompting on top of
    // our own Tauri modal. On Linux/macOS the .rdp body is left
    // untouched and the platform client gets the creds via CLI flags or
    // its own native dialog.
    #[cfg(target_os = "windows")]
    if let Some(c) = creds.as_ref() {
        body = inject_windows_credentials(&body, c)?;
    }
    let path = write_temp_rdp(&session_id, &body)?;
    spawn_rdp_client(&path, creds.as_ref())?;
    schedule_cleanup(path.clone());
    Ok(path.to_string_lossy().into_owned())
}

#[cfg(target_os = "windows")]
fn inject_windows_credentials(body: &str, c: &RdpCredentials) -> Result<String, String> {
    // mstsc reads:
    //   username:s:<user>
    //   domain:s:<domain>
    //   password 51:b:<DPAPI hex>
    //   prompt for credentials:i:0
    //
    // The DPAPI blob is the password — UTF-16LE, NO trailing NUL —
    // encrypted with CryptProtectData under the *current Windows session*
    // entropy. That ties the .rdp to this user on this machine, which is
    // exactly what we want: stealing the file alone doesn't yield the
    // password.
    let mut out = String::with_capacity(body.len() + 256);
    let strip = [
        "username:s:",
        "domain:s:",
        "password 51:b:",
        "prompt for credentials:",
        "clearpassword:s:",
    ];
    for line in body.lines() {
        if !strip.iter().any(|p| line.starts_with(p)) {
            out.push_str(line);
            out.push_str("\r\n");
        }
    }
    if !c.username.is_empty() {
        out.push_str(&format!("username:s:{}\r\n", c.username));
    }
    if !c.domain.is_empty() {
        out.push_str(&format!("domain:s:{}\r\n", c.domain));
    }
    if !c.password.is_empty() {
        let hex = dpapi_protect(&c.password)?;
        out.push_str(&format!("password 51:b:{}\r\n", hex));
    }
    out.push_str("prompt for credentials:i:0\r\n");
    Ok(out)
}

#[cfg(target_os = "windows")]
fn dpapi_protect(plaintext: &str) -> Result<String, String> {
    use windows::Win32::Foundation::LocalFree;
    use windows::Win32::Security::Cryptography::{CryptProtectData, CRYPT_INTEGER_BLOB};

    // UTF-16LE, NO trailing NUL — matches the format mstsc expects.
    let utf16: Vec<u16> = plaintext.encode_utf16().collect();
    let bytes: &[u8] =
        unsafe { std::slice::from_raw_parts(utf16.as_ptr() as *const u8, utf16.len() * 2) };
    let input = CRYPT_INTEGER_BLOB {
        cbData: bytes.len() as u32,
        pbData: bytes.as_ptr() as *mut u8,
    };
    let mut output = CRYPT_INTEGER_BLOB::default();
    unsafe {
        CryptProtectData(
            &input,
            None, // no display name
            None, // no extra entropy
            None, // reserved
            None, // no prompt struct
            0,    // flags
            &mut output,
        )
        .map_err(|e| format!("CryptProtectData: {e}"))?;
    }
    let blob = unsafe { std::slice::from_raw_parts(output.pbData, output.cbData as usize) };
    let hex: String = blob.iter().map(|b| format!("{:02X}", b)).collect();
    unsafe {
        let _ = LocalFree(Some(windows::Win32::Foundation::HLOCAL(
            output.pbData as *mut std::ffi::c_void,
        )));
    }
    Ok(hex)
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
fn spawn_rdp_client(path: &Path, _creds: Option<&RdpCredentials>) -> Result<(), String> {
    // mstsc.exe is in C:\Windows\System32 on every supported Windows
    // version. Using the full path avoids accidental PATH hijacks.
    // We do NOT pass /u: /p: on Windows — mstsc surfaces its own
    // credential dialog which the user expects, and embedding the
    // password on the command line would expose it in Task Manager.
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
fn spawn_rdp_client(path: &Path, _creds: Option<&RdpCredentials>) -> Result<(), String> {
    // `open <file>.rdp` dispatches to whichever app the user has set
    // as the default for .rdp — typically "Microsoft Remote Desktop"
    // from the App Store, which has its own credentials dialog.
    std::process::Command::new("/usr/bin/open")
        .arg(path)
        .spawn()
        .map(|_| ())
        .map_err(|e| format!("spawn open: {e}"))
}

#[cfg(target_os = "linux")]
fn spawn_rdp_client(path: &Path, creds: Option<&RdpCredentials>) -> Result<(), String> {
    // Both FreeRDP 2.x and 3.x accept the .rdp file as a positional
    // argument (`xfreerdp3 file.rdp [options]`). The `/load:` flag does
    // not exist in either branch — passing it makes FreeRDP try to open
    // a file literally named `/load:<path>` and exit with an error.
    //
    // `/cert:ignore` (FreeRDP 3) and `/cert-ignore` (FreeRDP 2) suppress
    // the interactive "Do you trust this certificate? (Y/T/N)" prompt
    // that FreeRDP fires on Windows hosts with self-signed RDP certs.
    // We spawn xfreerdp detached from any terminal, so without the flag
    // the prompt blocks forever and the user sees nothing happen. Trust
    // of the gateway TLS chain is still verified normally (we control
    // that cert); only the in-VM RDP cert is auto-trusted.
    // FreeRDP does NOT honor mstsc-style `usbdevicestoredirect`,
    // `use multimon`, `redirectsmartcards` etc. from the .rdp body — they're
    // Microsoft client extensions. We replicate them as CLI flags so the
    // Linux experience matches Windows out of the box.
    //
    //   /multimon          spread across every connected monitor
    //   /smartcard         expose host smart-card readers (PC/SC) to the VM
    //   /sound:sys:pulse   route VM audio to PulseAudio
    //   /microphone        let the VM hear the host microphone
    //   /clipboard         bidirectional clipboard sync
    //   /dynamic-resolution  resize the VM desktop when the window resizes
    //   /usb:auto          auto-redirect every host USB device. NOTE: USB
    //                      redirection requires either CAP_SYS_RAWIO on the
    //                      xfreerdp binary or running as root + a working
    //                      urbdrc kernel side. Smart cards go via PC/SC
    //                      (above) and do NOT need this capability.
    let extras_v3: &[&str] = &[
        "/cert:ignore",
        "/multimon",
        "/smartcard",
        "/sound:sys:pulse",
        "/microphone",
        "/clipboard",
        "/dynamic-resolution",
        "/usb:auto",
    ];
    let extras_v2: &[&str] = &[
        "/cert-ignore",
        "/multimon",
        "/smartcard",
        "/sound:sys:pulse",
        "/microphone",
        "/clipboard",
        "/dynamic-resolution",
        "/usb:auto",
    ];
    let mut v3 = vec![path.display().to_string()];
    v3.extend(extras_v3.iter().map(|s| s.to_string()));
    let mut v2 = vec![path.display().to_string()];
    v2.extend(extras_v2.iter().map(|s| s.to_string()));
    if let Some(c) = creds {
        // FreeRDP credential flags use the same `/u: /p: /d:` syntax in
        // both v2 and v3. Empty fields are skipped — passing `/p:` with
        // an empty value still suppresses the stdin prompt in v3, so
        // the user can hit "Submit" with just a username if their VM
        // accepts anonymous (rare, but legal).
        if !c.username.is_empty() {
            v3.push(format!("/u:{}", c.username));
            v2.push(format!("/u:{}", c.username));
        }
        if !c.password.is_empty() {
            v3.push(format!("/p:{}", c.password));
            v2.push(format!("/p:{}", c.password));
        }
        if !c.domain.is_empty() {
            v3.push(format!("/d:{}", c.domain));
            v2.push(format!("/d:{}", c.domain));
        }
    }
    let candidates: &[(&str, &Vec<String>)] = &[
        ("xfreerdp3", &v3),
        ("wlfreerdp3", &v3),
        ("xfreerdp", &v2),
        ("wlfreerdp", &v2),
    ];
    for (bin, args) in candidates {
        match std::process::Command::new(bin).args(*args).spawn() {
            Ok(_) => {
                // Do NOT log the full args slice — it contains `/p:<password>`.
                tracing::info!("[rdp] spawned {bin} with {} arg(s)", args.len());
                return Ok(());
            }
            Err(e) => tracing::debug!("[rdp] {bin} spawn failed: {e}"),
        }
    }
    Err("no RDP client found (install xfreerdp or xfreerdp3)".into())
}

fn schedule_cleanup(path: PathBuf) {
    std::thread::spawn(move || {
        std::thread::sleep(Duration::from_secs(60));
        let _ = fs::remove_file(&path);
    });
}
