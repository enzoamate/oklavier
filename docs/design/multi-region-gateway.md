# Design — Multi-region RD Gateway

**Status**: draft, not yet implemented.
**Author**: Enzo AMATE
**Last update**: 2026-05-25

## 1. Problem

Today an Oklavier deployment is **1 core + N agents** spread across
regions (Paris, Marseille, Lattes…). The desktop client opens an RDP
tunnel to a single centralized gateway co-located with the core.

When the user (in Paris) wants to reach a VM hosted by the Paris
**agent** but the core is in Marseille, every byte of RDP traffic
transits Paris → Marseille → Paris. Symptoms:
- Visible cursor lag, especially with high-bandwidth payloads (video,
  screen sharing, audio).
- Doubled WAN bill on the operator's egress.
- Cross-region outage on one link kills sessions in all regions.

The goal is to keep the **control plane centralized** (auth, workspace
catalog, session lifecycle) while making the **data plane regional**
(RDP tunnels stay inside the region of the VM).

## 2. Non-goals

- Not pushing the core itself into every region (too much DB / Keycloak
  duplication).
- Not implementing peer-to-peer / WebRTC fallback (too complex; falls
  back to standard MS-TSGU only).
- Not a hot-failover scheme — if the Paris gateway goes down, Paris
  users wait, they don't get rerouted to Marseille (would expose
  the cross-region triangle anyway).

## 3. Architecture

```
                       ┌─────────────────────────────┐
                       │ User in Paris               │
                       │ (Oklavier Desktop client)   │
                       └─┬──────────────────────────┬┘
        SSO / list ws    │                          │  RDP tunnel
        (kbps)           │                          │  (Mbps)
                         ▼                          ▼
                ┌────────────────┐         ┌────────────────────┐
                │ oklavier-core  │         │ gw-paris.op.example│
                │  (Marseille)   │         │  oklavier-gateway  │
                │  API + DB      │         │  + rdpgw           │
                │  + Keycloak    │         └────────┬───────────┘
                │  + Dashboard   │                  │ intra-Paris
                └─────┬──────────┘                  ▼
                      │                  ┌────────────────────┐
                      │ admit-bearer     │ oklavier-agent-paris│
                      │ over WAN (kbps)  │ + KubeVirt VM       │
                      ▼                  │  → Windows VM       │
                ┌──────────────────┐     └────────────────────┘
                │ oklavier-agent-* │
                │ enrolled, regions│
                └──────────────────┘

Same model in Marseille, Lattes — each region's RDP traffic stays
inside that region. Only API REST calls (small, fast) cross the WAN.
```

## 4. Data model changes

### 4.1 `agent` (existing table, new columns)

```sql
ALTER TABLE agent
  ADD COLUMN region TEXT NOT NULL DEFAULT 'default',
  ADD COLUMN gateway_hostname TEXT,                   -- "gw-paris.oklavier.example.com"
  ADD COLUMN gateway_signing_key_enc BYTEA,           -- encrypted with encryption-key
  ADD COLUMN gateway_loadbalancer_ip TEXT,            -- "10.5.1.7" (informational)
  ADD COLUMN gateway_state TEXT NOT NULL DEFAULT 'pending'
    CHECK (gateway_state IN ('pending','ready','draining','down'));
```

`region` is a short label the operator picks; clients never see it
verbatim, only via `gateway_hostname`.

`gateway_signing_key_enc` is a per-region HMAC-32-bytes shared between
the regional rdpgw and the core API (the core needs it to mint PAA
tokens that the regional rdpgw will validate).

### 4.2 No new tables

The agent already carries enrollment metadata; we extend it.

## 5. API contract

### 5.1 Modified — `/api/sessions/:id/rdp`

Today the handler reads global env `OKLAVIER_RDPGW_HOST` +
`OKLAVIER_RDPGW_SECRET`. We change to **per-session resolution**:

```go
session := db.GetSession(sessionID)
agent  := db.GetAgent(session.AgentID)

// Fallback to global env if the agent is on the legacy single-gateway
// model (zero migration cost for existing deployments).
gwHost   := agent.GatewayHostname
gwSecret := auth.DecryptSigningKey(agent.GatewaySigningKeyEnc, encryptionKey)
if gwHost == "" {
    gwHost   = os.Getenv("OKLAVIER_RDPGW_HOST")
    gwSecret = []byte(os.Getenv("OKLAVIER_RDPGW_SECRET"))
}

paaToken, _ := auth.GenerateRDPGatewayTokenWithSecret(
    userID, vmHostPort, clientIP, ttl, gwSecret,
)
w(fmt.Sprintf("gatewayhostname:s:%s", gwHost))
w(fmt.Sprintf("gatewayaccesstoken:s:%s", paaToken))
```

A new `GenerateRDPGatewayTokenWithSecret` factors out the key path
(today the global `rdpgwSecret` is read from a process-wide variable).

### 5.2 New — Agent enrollment / re-enrollment

```
POST /api/agent/enroll
  X-Agent-Token: <bootstrap-token>
  {
    "name": "agent-paris-01",
    "region": "paris",
    "gateway_hostname": "gw-paris.oklavier.example.com",
    "gateway_loadbalancer_ip": "192.0.2.50",
    "gateway_signing_key": "<32-char hex>"   // proposed by agent, accepted by core
  }
  → 200 { "agent_id": "...", "enrollment_status": "ready" }
```

The agent generates its signing key at first install (32 chars from
`/dev/urandom`) and includes it in the enrollment payload — the core
encrypts it before storage. From that point the agent and the core both
know it; the user data plane (rdpgw + core API) can mint + verify PAA
tokens regionally.

### 5.3 New — Admin endpoint to inspect / drain regions

```
GET  /api/admin/agents/regions
  → [
      { region: "paris",    agents: 1, gateway: "gw-paris.example.com",   state: "ready"  },
      { region: "marseille", agents: 2, gateway: "gw-marseille.example.com", state: "ready" }
    ]

POST /api/admin/agents/:id/gateway/drain
  → mark gateway_state='draining', the core stops minting new PAA tokens
    pointing at it, existing tunnels keep working until they idle out
```

## 6. Helm chart changes

The `oklavier-agent` chart (separate from `oklavier-core`) currently
ships the agent pod + KubeVirt CRDs. We add:

```
oklavier-agent/templates/
  agent-deployment.yaml          (existing)
  rdpgw.yaml                     (NEW — same as core, but agent-scoped)
  gateway-nginx.yaml             (NEW)
  secrets.yaml                   (NEW — local gateway signing key)
  ingress.yaml                   (NEW — optional, for regional TLS)
```

New values:

```yaml
gateway:
  enabled: true            # set to false for legacy single-gw deployments
  hostname: "gw-paris.oklavier.example.com"
  service:
    type: LoadBalancer
    loadBalancerIP: "192.0.2.50"
    annotations: {}
  tls:
    issuer: "letsencrypt-prod"     # cert-manager ClusterIssuer reference

rdpgw:
  enabled: true
  image:
    repository: ghcr.io/enzoamate/oklavier-rdpgw
    tag: preview-1
  resources: { … }
```

Each operator region runs `helm install oklavier-agent` with its own
`gateway.hostname` and gets its own TLS cert via cert-manager. The core
chart stays as-is (gateway optional there too — useful for the original
default region or for a pure-admin core without local VMs).

## 7. Agent changes (oklavier-agent)

At startup, the agent:

1. Reads `/etc/oklavier-agent/config.yaml` for its region label + gateway
   hostname (set by Helm).
2. Generates its gateway signing key on first run, persists it to a
   PVC-backed file mode 0600. Re-uses across pod restarts.
3. Calls `POST /api/agent/enroll` with the hostname + key.
4. Waits for the core's 200 OK; then ready.

The agent also exposes `/health` that includes `gateway_reachable`
(checks if its sibling rdpgw is up) so the core dashboard can show red
when a region is partially broken.

## 8. Frontend admin

New page `/admin/regions`:

```
┌─────────────────────────────────────────────────────────────┐
│ Régions Oklavier                                             │
├──────────┬────────────┬─────────────────────────┬────────────┤
│ paris    │ 1 agent    │ gw-paris.example.com    │ ✅ ready   │
│ marseille│ 2 agents   │ gw-marseille.example.com│ ✅ ready   │
│ lattes   │ 1 agent    │ gw-lattes.example.com   │ 🟡 draining│
└──────────┴────────────┴─────────────────────────┴────────────┘
```

Buttons per row: "Drain", "Restore", "Show enrollment doc".

## 9. Routing strategy

### 9.1 Default — VM region wins

A session's gateway is the one in the same region as the VM (i.e., the
agent that hosts it). This minimizes the most expensive hop (gateway →
VM, which carries the bulk of RDP traffic).

### 9.2 Optional — user-pinned region

Edge case: a user behind a corporate firewall only allowed to talk to
`gw-paris.example.com`. They want to access a VM in marseille. Either:

- Operator policy: each user belongs to a "preferred region" → core
  picks gw matching that region, even at the cost of cross-region VM
  tunneling.
- User opt-in: a hidden setting in the desktop client to pick a
  specific gateway hostname.

We start without this — operator can override via `agent.gateway_hostname`
in the DB if a real customer needs it.

### 9.3 Reconnection

If the user disconnects and reconnects within the 5-min PAA TTL, they
get a new PAA pointing at the same gateway (the agent record didn't
change). After the TTL, the next allocation re-evaluates — same
gateway in practice since the VM is still on the same agent.

## 10. Migration path

| Phase | Time | Deliverables |
|---|---|---|
| **0** (this doc) | done | Doc committed |
| **1** | ~1 day | Schema migration (agent table cols) + `DecryptSigningKey` helper + `GenerateRDPGatewayTokenWithSecret` |
| **2** | ~1 day | Agent enrollment endpoint + agent client side (gen key, POST enroll) |
| **3** | ~2 days | Helm chart `oklavier-agent` adds rdpgw + gateway templates + cert-manager Issuer wiring |
| **4** | ~0.5 day | Per-session gateway resolution in `/api/sessions/:id/rdp` (the smart-routing logic) |
| **5** | ~0.5 day | Frontend `/admin/regions` page |
| **6** | ~1 day | Documentation: "Deploy a new region" runbook |
| **7** | ~1 day | E2E test: 2 regions, user in region A connects to VM in region B (cross-region, manual override) |

**Total: ~7 days** of focused work for a first end-to-end multi-region
deployment.

## 11. Security considerations

- **Per-region signing key**: a compromised regional rdpgw can mint PAA
  tokens valid for its OWN gateway only. A core compromise still wins —
  but that's already the worst case.
- **Encrypted at rest**: gateway signing keys in DB encrypted with the
  cluster's `encryption-key`, decrypted only in-memory by the API
  process when minting tokens.
- **Tag re-issuance**: when an admin clicks "rotate region key" on the
  admin page, the API generates a new key, pushes to the agent via the
  enrollment endpoint (which now also accepts updates), and from that
  moment PAA tokens use the new key. Old tokens (TTL ≤ 5min) drain
  naturally.
- **Cross-region replay**: a PAA minted for `gw-paris` is rejected by
  `gw-marseille` because the HMAC keys differ. Defense in depth.
- **mTLS between core and regional gateway** (optional Phase 8): the
  rdpgw side accepts only enrollment / config updates from the core's
  mTLS client cert.
- **Network policies** in each region's namespace: the regional rdpgw
  only accepts traffic from the regional oklavier-gateway pod, agent
  only accepts from rdpgw + control-plane heartbeat from core.

## 12. Failure modes

| Failure | Impact | Mitigation |
|---|---|---|
| Regional gateway pod crash | All RDP sessions in that region drop | rdpgw replicas: 2 + readinessProbe; KubeVirt VMs survive (sessions reconnect once gw pod restarts) |
| Region's LoadBalancer IP unreachable | Same as above | Static reservation in MetalLB or external LB ; alert on `gateway_state=down` |
| Cert-manager renewal fails | TLS expired → mstsc refuses | Monitoring `cert.status.notBefore < now + 14d` ; alert |
| Region loses link to core | New sessions can't be created (control plane), but existing sessions keep working (regional data plane stands alone for the TTL of the PAA + the connection idle) | Acceptable for short outages; no auto-promotion |
| Stale `gateway_signing_key` after rotation | Existing tokens valid for ≤5min still work, new ones use the new key — no downtime | Built-in via the 5-min TTL |
| Operator forgets to set up DNS for `gw-region.example.com` | Clients can't connect | Helm chart `helm test` checks DNS resolution before declaring ready |

## 13. Open questions

1. Do we want `gateway_hostname` to be unique per agent, or per region?
   (Multiple agents in the same region can share the same hostname /
   LoadBalancer IP.)
2. Should the operator be allowed to NOT deploy a regional gateway at
   all (legacy single-gw mode in the chart) ? Yes — the design above
   keeps `OKLAVIER_RDPGW_HOST` env fallback to honor this.
3. Should the desktop client cache the last successful gateway hostname
   to short-circuit `/api/sessions/:id/rdp` on retry? Probably not — the
   .rdp always carries the gateway hostname, and a retry re-fetches.
4. How do we handle a user moving between regions mid-day (laptop
   carried to another office) ? Today: same VM, same gateway, just
   different network latency from the user side. Tomorrow with
   user-pinned region: the operator may want sticky session.

## 14. Out of scope

- Multi-tenant gateway sharing (multiple operators per gateway): each
  Oklavier deployment owns its gateways.
- Cross-region VM migration (KubeVirt live migration across hypervisors
  in different geos) — not on the roadmap, sessions stay where the VM
  was provisioned.
- WebRTC / TURN data plane — too complex relative to standard MS-TSGU
  over HTTPS, and TURN doesn't solve the latency triangle.
