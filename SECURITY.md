# Security Policy

## Supported Versions

| Version | Supported |
|---------|-----------|
| 1.0.x   | ✅ |
| < 1.0   | ❌ |

## Reporting a Vulnerability

**Do not open a public issue for security vulnerabilities.**

Please report privately via GitHub:

1. Go to https://github.com/enzoamate/oklavier/security/advisories/new
2. Or email **eamate@oklavier.com** with the details

Include:
- A description of the vulnerability
- Steps to reproduce (or a proof-of-concept)
- Affected versions
- Potential impact

You will receive an acknowledgement within **72 hours**, a fix timeline within **7 days**, and credit in the security advisory once the fix is released (unless you prefer to remain anonymous).

## Disclosure Policy

We follow coordinated disclosure: the vulnerability is kept private until a patched release is available, then published as a [GitHub Security Advisory](https://github.com/enzoamate/oklavier/security/advisories) with a CVE if applicable.

---

## Security Posture

This section documents design choices that look unusual on a first read,
with the threat model they protect against and the compensating controls.
It is intended for security reviewers (red team / pentest / customer
due-diligence) so intentional trade-offs aren't flagged as bugs.

### Threat model

- **Primary asset**: regulated / business workspaces (Windows VMs) and
  the data they hold.
- **Out of scope**: physical access to operator hardware, full Kubernetes
  cluster compromise, DDoS exhaustion of the LoadBalancer.
- **Adversaries we care about**:
  - Network attacker between user and operator (TLS).
  - Compromised user account on the dashboard (least-privilege +
    audit log).
  - Stolen laptop with installed desktop client (token TTLs, DPAPI).
  - Malicious operator employee (separation of duties, audit log).
  - Supply-chain (signed releases, pinned deps, Dependabot).

### Trust boundaries

```
User browser   ──HTTPS──►  edge openresty  ──HTTP──►  oklavier-gateway (nginx)
                                                          ├─►  oklavier-front  (Next.js BFF, X-Oklavier-Internal)
                                                          │       └─►  oklavier-api  (Go, AuthRequired)
                                                          └─►  rdpgw   ──TCP 3389──►  Windows VM

User desktop   ──HTTPS──►  edge openresty  ──HTTP──►  oklavier-gateway (nginx)
mstsc/xfreerdp  ──MS-TSGU──►  rdpgw  ──TCP 3389──►  VM
```

The chart's edge nginx is the single in-cluster ingress; everything else
runs on ClusterIP. `NetworkPolicy` enforces default-deny at the CNI
layer for clusters whose CNI supports it.

### Choices that look weird but aren't bugs

#### 1. `tunnelOwnerMatches` patched in our rdpgw fork
*Where*: `bolkedebruin/rdpgw` fork at `ghcr.io/enzoamate/oklavier-rdpgw`.
*What we changed*: the upstream check rejects RDGIN if the cached
tunnel's `UserName` differs from the new request's `UserName`. We relax
this to "reject only if BOTH are set and they differ".
*Why*: FreeRDP 2.x/3.x doesn't share the HTTP session cookie between
its two parallel connections; both halves arrive with empty `UserName`
and the upstream check fails universally. The PAA token is the actual
auth and ships inside the protocol packets, not the HTTP cookie.
*Compensating controls*:
- `Rdg-Connection-Id` is an unguessable client-chosen UUIDv4 (122 bits
  entropy). Hijacking a tunnel requires guessing it inside the 5-min
  TTL window — practically impossible.
- Client-IP correlation is STILL enforced (see §2).
- PAA token signed HS256 with a 32-char secret shared between API and
  rdpgw only via the in-cluster `oklavier-secrets`.

#### 2. `Security.VerifyClientIp: true`
*What it does*: rdpgw refuses a tunnel attempt whose TCP source IP
doesn't match the `clientIp` claim in the PAA token.
*The catch*: that source IP is resolved against rdpgw's
`TrustedProxies` config — without trusting the chart's edge nginx, the
"source IP" would always be the nginx pod IP and the check would be
meaningless. So `Server.TrustedProxies` is configured to the cluster
pod CIDRs.
*Implication for review*: tightening the CIDR set to the actual pod
network of your cluster is a hardening win — don't ship the wide
RFC1918 default to a multi-tenant cluster.

#### 3. `/cert:ignore` for xfreerdp on Linux
*What it does*: tells xfreerdp to NOT validate the TLS cert of the
Windows VM (RDP-side cert, NOT the gateway cert which is always
validated).
*Why*: KubeVirt VMs use the default self-signed cert generated at first
boot. There is no production-trusted PKI on the in-cluster VM network.
*Why this is acceptable*: the MITM surface is the in-cluster network
between rdpgw and the VM. Anyone with that level of access has already
compromised the cluster.
*Roadmap*: cert-manager-issued certs on the VMs in v0.2 will let us
drop this flag.

#### 4. CSP retains `unsafe-inline` for `style-src` + `script-src`
*Why*: Next.js 16 emits inline `<style>` and `<script>` for hydration
and dynamic imports. Nonce-based CSP requires a custom middleware and
would force every third-party component (Tailwind, shadcn/ui) to be
patched.
*What we did tighten*:
- `connect-src` narrowed from `https: wss:` to `'self'` plus an
  operator-controlled allow-list (`OKLAVIER_ALLOWED_CONNECT_HOSTS`).
- `default-src 'self'` + `frame-ancestors 'none'` + `object-src 'none'`
  block the main XSS exfiltration paths.
- `script-src` doesn't include `'unsafe-eval'`.
- The only third-party CDN entry is `cdn.jsdelivr.net` for the
  Guacamole bundle — SRI-pinning planned in v0.2.

#### 5. Tokens stored in plain JSON on disk
*Where*: Linux + macOS desktop client
(`~/.local/share/oklavier-desktop/tokens.json`).
*Why*: the `keyring` crate against Linux Secret Service / D-Bus is
unreliable across distros. File mode 0600 is durable everywhere.
*Why this is acceptable*:
- Other user accounts on the same host cannot read the file (0600).
- A root-level attacker on the user's machine has already won.
- Tokens have 30-min TTL with one-time-refresh rotation.
*Windows uses DPAPI* for the password in the `.rdp` file already; we
will extend it to `tokens.json` in v0.2.

#### 6. MSI installer is not EV-code-signed
*Why*: deferred to post-MVP.
*What it means for users*: Windows SmartScreen shows a warning on first
install. After ~3000 verified installs SmartScreen builds reputation
organically.
*This is a UX issue, not a crypto risk*: the installer's contents are
signed by our Ed25519 key (via Tauri's updater plugin) and the
auto-update path refuses to install anything that doesn't verify
against the public key baked into the running binary.

### Crypto inventory

| Purpose | Algorithm | Key length | Rotation |
|---|---|---|---|
| API access/refresh tokens | HS256 JWT | 32+ chars | manual via helm |
| RD Gateway PAA token | HS256 JWT | exactly 32 chars | manual via helm |
| Desktop OAuth broker code | random hex | 32 bytes | single-use, 60s TTL |
| Desktop installer (auto-update) | Ed25519 minisign | n/a | privkey in GitHub Secret |
| Windows `.rdp` password | DPAPI per-user | n/a | tied to Windows session |
| Edge TLS | Let's Encrypt | 2048 RSA | 90 days auto |

### Audit log

`audit_log` table (Postgres, indexed by `created_at DESC`) tracks:
- `oidc_login` — successful SSO with provider ID.
- `create` / `destroy` — workspace session lifecycle.
- `rdp_fetched` — every `.rdp` generation including gateway mode +
  VM IP + user IP + user-agent. Forensic teams use this to reconcile
  a tunnel back to its requester after the `.rdp` is deleted.
- `unauthorized` — failed auth attempts with attempted resource.

What's NOT in the audit log (yet, v0.2):
- Auto-update polls (`/api/desktop/update.json`) — high volume; in the
  regular access log instead.
- Per-tile clicks in the dashboard.
