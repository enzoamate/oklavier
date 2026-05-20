# Oklavier Desktop

Native cross-platform client for Oklavier. Same UX as the browser dashboard, but
launches workspaces through a real RDP client (mstsc on Windows, FreeRDP elsewhere)
so smart cards, USB devices, multi-monitor, low-latency audio and full clipboard
all work — features the browser viewer cannot deliver due to the Web sandbox.

## Why a native client

The Oklavier browser viewer (Apache Guacamole based) cannot redirect:

- Smart cards (CCID class) — including notary CPN cards and YubiKey-PIV
- USB mass storage
- Audio class USB (headsets)
- Webcams via UVC HID controls
- HID FIDO authenticators *into the remote session* (WebAuthn covers them
  for local browser auth only)

These limitations are inherent to the W3C WebUSB blocklist and cannot be lifted
by any amount of work on the server side. Every commercial competitor
(Citrix Workspace App, VMware Horizon Client, Microsoft Windows App) ships a
native client for the same reasons.

Oklavier Desktop is **complementary** to the browser viewer, not a replacement.
Users who do not need redirected peripherals (demo, light usage, mobile) keep
using `oklavier.example.com`. Users who need smart cards download Desktop.

## Architecture overview

```
   ┌──── Oklavier Desktop (Tauri 2) ────────────────────────┐
   │  Native UI (Rust + webview)                            │
   │  Job: OIDC login, list workspaces, spawn RDP client    │
   │  Never touches USB / smart cards itself.               │
   └─────────────────────┬──────────────────────────────────┘
                         │ spawn with generated .rdp file
   ┌─────────────────────▼──────────────────────────────────┐
   │  mstsc.exe (Windows) / xfreerdp / Microsoft RD (Mac)   │
   │  Full RDP feature set incl. CCID + URBDRC + multimon   │
   └─────────────────────┬──────────────────────────────────┘
                         │ HTTPS:443 (MS-TSGU protocol)
   ┌─────────────────────▼──────────────────────────────────┐
   │  rdpgw on the Oklavier cluster (WAN-reachable)         │
   │  Validates JWT issued by Keycloak                      │
   │  Proxies TCP:3389 to the user's VM (internal network)  │
   └─────────────────────┬──────────────────────────────────┘
                         │ TCP:3389 intra-cluster
                  [Windows VM in the kubevirt namespace]
```

The Desktop app **never speaks RDP itself**. It is a launcher + auth client.
The native RDP client and the RD Gateway do all the heavy lifting.

## SSO login flow (Authorization Code + PKCE)

1. App shows a single button "Se connecter".
2. Click → opens the user's default browser at
   `https://sso.example.com/realms/infra/protocol/openid-connect/auth?...`
3. User logs into Keycloak.
4. Keycloak redirects to `oklavier://auth-callback?code=...&state=...`.
5. The OS routes the custom scheme back to the Desktop app
   (`oklavier://` is registered by the installer).
6. App exchanges the code for an access + refresh token, stores them in the
   OS keychain (Windows Credential Manager / macOS Keychain / Secret Service).
7. App calls `GET /api/workspaces` with the bearer.

## Launch flow

1. User clicks "Ouvrir" on a workspace tile in the Desktop UI.
2. App calls `POST /api/sessions/:id/rdp` with the bearer.
3. Oklavier API returns a `.rdp` file body containing:
   - `full address:s:<vm_ip>:3389`
   - `gatewayhostname:s:gateway.example.com`
   - `gatewayusagemethod:i:1`
   - `gatewaycredentialssource:i:5` (cookie-based; the token is the cookie)
   - `gatewayaccesstoken:s:<short-lived JWT bound to this session>`
   - `username:s:<vm_user>`
   - `password 51:b:<DPAPI-encrypted password>` (Windows-encrypted)
   - `redirectsmartcards:i:1`
   - `usbdevicestoredirect:s:*`
   - `redirectprinters:i:1`
   - `audiocapturemode:i:1`
   - `use multimon:i:1`
   - `authentication level:i:2`
4. App writes the file to a temp dir and spawns the platform RDP client:
   - Windows: `mstsc.exe <file>.rdp`
   - macOS: `open -a "Microsoft Remote Desktop" <file>.rdp`
   - Linux: `xfreerdp /load:<file>.rdp`
5. mstsc connects to `gateway.example.com:443` via HTTPS, presents the
   gateway token. rdpgw validates it (with Keycloak public keys) and opens a
   TCP tunnel to the VM's 3389. mstsc thinks it is talking RDP to the VM
   directly — every channel works as if the device were physically plugged
   into the VM.

## Repository layout (planned)

```
oklavier-desktop/
├── README.md               # this file
├── src-tauri/              # Rust backend (auth + launcher)
│   ├── Cargo.toml
│   ├── tauri.conf.json     # custom URL scheme registration
│   └── src/
│       ├── main.rs
│       ├── auth.rs         # OIDC PKCE flow
│       ├── api.rs          # calls to Oklavier API
│       └── rdp.rs          # .rdp temp file + spawn platform client
└── src/                    # Frontend (TypeScript + React or Solid)
    ├── main.tsx
    ├── pages/
    │   ├── Login.tsx
    │   └── Workspaces.tsx
    └── components/
```

## Code signing

- **Windows**: EV code signing certificate (~250–400€/year via SSL.com or
  Sectigo) eliminates SmartScreen prompts after a few weeks of build-up.
  Without it, SmartScreen warns on first launch until reputation is earned.
- **macOS**: Apple Developer Program (99 $/year) + notarization.
- **Linux**: GPG-signed `.deb` / `.rpm` repositories.

## Auto-update

`tauri-plugin-updater` pulls signed releases from `releases.oklavier.example.com`
(GitHub Releases mirror). The user sees a small notification, clicks once,
installer downloads + restarts the app.

## Status

This directory is the home of the upcoming Desktop client. The Tauri project
itself is not yet initialized — it will be created in a follow-up commit once
the RD Gateway is deployed on the cluster (so we have a real endpoint to
authenticate against during development).

Tracking: GitHub issue **#TBD — "Native desktop client with RD Gateway"**.
