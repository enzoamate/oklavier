# Design — TSE multi-user (Terminal Server / RDS pool)

**Status**: draft, not yet implemented.
**Author**: Enzo AMATE
**Last update**: 2026-05-25

## 1. Goal

Add a new `workspace.type = "tse_pool"` that maps **N Oklavier users to a
single Windows Server VM** running the RD Session Host role. Each user
opens their own Windows session via RDP on the same host, with their own
profile, desktop, and registry hive.

Use cases:
- Études d'avocats: 10-15 collaborators sharing a single billing/document VM.
- Notarial firms: clercs + notaires accessing Septeo / Genapi from a pool.
- Backoffice: AS400 / mainframe terminal apps published as RemoteApp.

## 2. Non-goals

- Replacing the existing 1-user-per-VM model (both coexist).
- Custom Windows fork.
- Reimplementing the RD Connection Broker (we use Microsoft's built-in).
- Self-managed AD for tiny operators (we default to local accounts in
  Phase 1; AD comes in Phase 2).

## 3. Architecture

```
                              ┌─────────────────────────┐
                              │  Oklavier Desktop / Web │
                              └────────────┬────────────┘
                                           │ HTTPS / OAuth broker
                                           ▼
                                  ┌────────────────┐
                                  │ Oklavier API   │
                                  │  (Go Fiber)    │
                                  └──┬────┬────┬───┘
                              allocate│ rdp│ adm│ heartbeat
                                      ▼    ▼    ▲
                              ┌────────────────────┐
                              │ oklavier-agent     │
                              │  (TSE pool driver) │
                              └─────────┬──────────┘
                                        │ WinRM / WMI
                            ┌───────────┴───────────┐
                            ▼                       ▼
                  ┌──────────────────┐    ┌──────────────────┐
                  │ Windows Server   │    │ Windows Server   │
                  │ TSE Host #1      │    │ TSE Host #2      │
                  │ ├ user_alice     │    │ ├ user_dave      │
                  │ ├ user_bob       │    │ ├ user_eva       │
                  │ └ user_charlie   │    │ └ user_frank     │
                  └─────────┬────────┘    └─────────┬────────┘
                            │                       │
                            └───────────┬───────────┘
                                        ▼
                            ┌────────────────────────┐
                            │ AD Domain Controller   │
                            │ (Phase 2+, optional)   │
                            └────────────────────────┘

   Tunnel: mstsc/xfreerdp ──HTTPS──► oklavier-gateway ──► rdpgw ──► TSE host
```

## 4. Data model changes

### 4.1 `workspace` (existing table, new columns)

```sql
ALTER TABLE workspace
  ADD COLUMN tse_max_sessions_per_host INT DEFAULT 15,
  ADD COLUMN tse_publish_mode TEXT DEFAULT 'desktop'
    CHECK (tse_publish_mode IN ('desktop', 'remoteapp')),
  ADD COLUMN tse_remoteapp_path TEXT DEFAULT '',
  ADD COLUMN tse_ad_domain TEXT DEFAULT '';
```

`workspace_type` already accepts arbitrary strings; we add the literal
`"tse_pool"` to the allow-list.

### 4.2 `tse_pool_host` (new)

```sql
CREATE TABLE tse_pool_host (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  workspace_id UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
  vm_address TEXT NOT NULL,                -- e.g. "rds-01.internal:3389"
  current_sessions INT NOT NULL DEFAULT 0, -- updated via heartbeat
  max_sessions INT NOT NULL DEFAULT 15,
  state TEXT NOT NULL DEFAULT 'ready'      -- 'ready'|'draining'|'down'
    CHECK (state IN ('ready', 'draining', 'down')),
  last_heartbeat_at TIMESTAMPTZ,
  agent_id TEXT REFERENCES agent(id),
  created_at TIMESTAMPTZ DEFAULT now()
);
CREATE INDEX idx_tse_pool_host_workspace ON tse_pool_host(workspace_id, state);
```

### 4.3 `windows_account` (new)

```sql
CREATE TABLE windows_account (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  oklavier_user_id TEXT NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
  tse_workspace_id UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
  ad_username TEXT NOT NULL,                -- sAMAccountName
  password_encrypted BYTEA NOT NULL,        -- AES-GCM with encryption-key
  created_at TIMESTAMPTZ DEFAULT now(),
  disabled_at TIMESTAMPTZ,                  -- soft delete for revocation
  UNIQUE (oklavier_user_id, tse_workspace_id)
);
```

The password is regenerated lazily (rotate on every revocation event) and
pushed to the TSE host via WinRM `Set-LocalUser` (Phase 1) or `Set-ADAccountPassword` (Phase 2+).

### 4.4 `workspace_session` (existing, new column)

```sql
ALTER TABLE workspace_session
  ADD COLUMN tse_host_id UUID REFERENCES tse_pool_host(id),
  ADD COLUMN windows_logon_status TEXT DEFAULT 'starting'
    CHECK (windows_logon_status IN ('starting','active','disconnected','ended'));
```

For tse_pool sessions, `container_ip` becomes the TSE host IP, and
destroy means logoff (`quser /logoff`) — NOT VM destruction.

## 5. API contract

### 5.1 New endpoints

```
GET  /api/workspaces/:id/tse/capacity
     → {total: 30, available: 18, queue_length: 0}

POST /api/sessions   (action=create, workspace_type=tse_pool)
     → { session_id, host_address: "rds-01:3389",
         ad_username: "alice.dupont",
         /* password sent via .rdp DPAPI on Windows or /p: on Linux only */ }

GET  /api/admin/tse/hosts
     → list of all hosts + sessions count + state

POST /api/admin/tse/hosts/:id/drain
     → mark host draining (no new sessions, existing keep running)

POST /api/agent/tse/heartbeat
     Body: { host_id, sessions: [{ad_username, state, logon_time}] }
```

### 5.2 Modified endpoints

`GET /api/sessions/:id/rdp` for tse_pool sessions:
- `full address` claim: TSE host IP
- `username` claim: AD/local username from `windows_account`
- `domain` claim: workspace's `tse_ad_domain` (if any)
- Windows: DPAPI-embedded `password 51:b:<blob>` from `windows_account.password_encrypted` (re-encrypted under user's session key)
- Linux: `/u: /p: /d:` flags

### 5.3 Allocation algorithm

```python
def allocate(workspace_id, user_id):
    if user_already_has_session(user_id, workspace_id):
        return existing_session  # reconnect to same TSE host

    hosts = SELECT tse_pool_host WHERE
      workspace_id = ? AND state = 'ready'
      AND current_sessions < max_sessions
      AND last_heartbeat_at > now() - 30s
      ORDER BY (current_sessions::float / max_sessions) ASC
      LIMIT 1

    if not hosts:
        return 503  # queue here in Phase 3+

    host = hosts[0]
    ensure_windows_account(user_id, workspace_id)
    record_session(host_id=host.id, status='starting')
    return rdp_payload(host, account)
```

## 6. Agent changes (oklavier-agent)

New module `tse_driver.go`:

```go
func (a *Agent) StartTSEMonitor(host TSEHost) {
    ticker := time.NewTicker(5 * time.Second)
    for range ticker.C {
        sessions := a.queryWinSessions(host)  // qwinsta /server:<host>
        a.postHeartbeat(host.ID, sessions)
    }
}

func (a *Agent) queryWinSessions(host TSEHost) []WinSession {
    // SSH/WinRM into host, parse `quser`
    // returns: [{username, state: active|disc, idle_time, logon_time}]
}

func (a *Agent) ProvisionAccount(host TSEHost, user OklavierUser) (creds Creds) {
    // Phase 1: New-LocalUser via WinRM
    // Phase 2: New-ADUser against AD DC
    // Generates random password, returns to API for storage
}
```

## 7. VM image (Windows Server TSE)

Built via Packer template at `oklavier-images/tse-host/`:

- Base: Windows Server 2022 Datacenter (KVM-virtio drivers slipstreamed)
- Roles: RD Session Host, RD Licensing (Phase 3)
- Phase 1: workgroup-mode with local accounts
- Phase 2+: domain-joined to `oklavier.local` AD
- FSLogix Profile Container mounted to NFS/SMB share (Phase 2+)
- Group Policies baked in:
  - `HKLM\Software\Policies\Microsoft\Windows NT\Terminal Services`:
    - `fDisableClip=1` — clipboard isolation
    - `fDisableCdm=0` (drives) — Oklavier per-session opt-in
    - `fDisableAudioCapture=1`
  - User Rights Assignment: deny `SeInteractiveLogonRight` to admins (only RDP-allowed group)
  - `HKLM\Software\Microsoft\Windows\CurrentVersion\Policies\System`:
    - `HideFastUserSwitching=1`
- AppLocker default-deny + per-app whitelist
- Microsoft Defender for Endpoint (ATP) per-user heuristics enabled
- Auto-update via WSUS or Windows Update for Business
- Oklavier agent companion (Windows Service) installed

Provisioning flow:
```
packer build tse-host.pkr.hcl
  → produces qcow2 + .vhd
  → upload to operator's image registry
  → KubeVirt VirtualMachine resource references it
  → KubeVirt VM exposes RDP 3389 inside cluster network
```

## 8. AD integration options

| Option | Pros | Cons | Phase |
|---|---|---|---|
| **A. Self-hosted Samba 4 DC** | No operator IT dep | Oklavier owns AD HA/backup | Phase 2 |
| **B. Federate with operator AD** | SSO, existing acccounts | Requires AD admin to delegate OU | Phase 4 |
| **C. Local accounts only** | Simplest, no AD needed | Caps ~30 users, manual password resets | Phase 1 |

We start with C, upgrade to A for v0.4, offer B as an opt-in for big operators.

## 9. Licensing — Microsoft RDS CALs

**Legal requirement**: each user (or device) accessing a TSE host MUST
have an RDS CAL. Oklavier doesn't sell CALs — operator buys them from
Microsoft CSP and licenses are deployed on the RD Licensing role.

- ~$130/user/year for Per User CAL
- ~$110/device/year for Per Device CAL
- We emit an audit report monthly: `tse_concurrent_users_max × days = CAL-days consumed`

Failure mode: without licenses, TSE works in a 120-day grace period then
refuses connections. Oklavier surface this via the admin dashboard
(red banner with days remaining).

## 10. Capacity & load balancing

- **Heartbeat interval**: 5s, agent → API
- **Stale threshold**: 30s without heartbeat → host marked `down`
- **Allocation**: least-loaded `ready` host
- **Reconnection**: a user who lost their session is routed back to the
  same host within 4h (keeps profile / open apps via FSLogix when
  applicable)
- **Drain mode**: admin click → `state = 'draining'` → no new sessions →
  host can be safely rebooted for patches once `current_sessions = 0`
- **Queue (Phase 3)**: if all hosts ≥ 90%, return 202 + WebSocket
  channel to push allocation when a slot frees

## 11. Migration path

| Phase | Time | Deliverables |
|---|---|---|
| **0** (this design doc) | done | Schema migration committed, API parses `tse_pool` but rejects 503 until Phase 1 |
| **1** | ~3 weeks | Agent heartbeat, allocation, 1 TSE host with local accounts, e2e test 5 users |
| **2** | ~2 weeks | Self-hosted AD (Samba 4) + JIT account creation + FSLogix |
| **3** | ~1.5 weeks | Multi-host load balancing + drain mode + admin dashboard tile |
| **4** | ~2 weeks | Operator AD federation + LDAP user import |
| **5** | ~1 week | RemoteApp publish mode |
| **6** | ~1 week | RDS CAL audit report + grace-period banner |

**Total**: ~10 weeks for the full picture. MVP (Phases 0+1) = 3 weeks.

## 12. Security considerations specific to TSE

Cross-session attack surface is the headline risk. Mitigations:

| Vector | Mitigation |
|---|---|
| Read `C:\Users\<other>` | NTFS ACL deny non-Admin + AppLocker default-deny |
| Clipboard cross-paste | GPO `fDisableClip=1` + Windows 11 23H2+ block |
| Process enumeration (`tasklist`) | GPO `Display logged-on users` denied to non-admin |
| Audio leak between sessions | mstsc `/audiomode:0` enforced from operator-controlled .rdp template |
| One user RCE → 15 users compromised | AppLocker / WDAC + Defender ATP + LAPS rotates local admin pw daily |
| Recycle Bin cross-user read | GPO `NoRecycleFiles=1` per user |
| `%TEMP%` cross-user inspection | Per-user temp via `Set-Item Env:TEMP` and FSLogix container |
| FSLogix profile leak across hosts | SMB share ACL: profile only readable by owner SID |
| AD service account compromise | Read-only DC + tier-0 isolation; Oklavier API uses constrained delegation |
| Insider operator admin reads sessions | Per-session Windows audit (4624/4634) cross-referenced with Oklavier `audit_log` table (already WORM after Phase 2 hardening) |
| Auto-update of TSE image breaking pool | Blue/green: 2 versions in parallel + drain old |

## 13. Open questions to validate before coding

1. Is the operator providing their own RDS CALs, or do we resell?
2. Self-hosted Samba 4 vs requiring real Windows DC — for compliance?
3. FSLogix license (Microsoft 365 E3+) — included for client or operator buys?
4. What's the persistence tier for user `%APPDATA%`? FSLogix container on
   PVC? NFS? S3-backed gateway?
5. License grace period UI: warning at 30 days remaining? Hard block?

## 14. Out of scope (future ideas)

- Linux Terminal Server pool (xrdp + xorgxrdp) — same architecture, different image.
- macOS Terminal Server pool (not supported by Apple licensing).
- VDI on top of TSE (full VMs per user on the same hypervisor as the TSE pool).
- Bring-your-own-Windows-license (BYOL) for clients with existing SA contracts.
