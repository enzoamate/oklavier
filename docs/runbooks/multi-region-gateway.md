# Runbook — Multi-region RD Gateway

**Audience**: cluster operators who deploy regional Oklavier agents.
**Last update**: 2026-05-25
**See also**: [`docs/design/multi-region-gateway.md`](../design/multi-region-gateway.md) for the why.

This runbook covers the **operational tasks** for the per-region
gateway model shipped in MR-GW phases 1-5: enrolling a new region,
rotating a leaked signing key, and diagnosing a failed PAA tunnel.

---

## 1. Enroll a new region

Each region runs its own `oklavier-agent` Helm release + its own
`rdpgw` + edge-nginx, sitting behind a unique public hostname (e.g.
`gw-lattes.oklavier.example.com`). The agent registers that hostname
and a freshly-generated 32-byte HMAC key with the core on boot.

### 1.1. Pre-flight

You need, in the target region:

- A Kubernetes cluster (any CNI; pod CIDR within RFC1918 unless you
  edit `Server.TrustedProxies` in `rdpgw.yaml`).
- A `ClusterIssuer` (typically cert-manager + Let's Encrypt
  HTTP-01) — pre-provisioned by the platform team or a one-off Job.
- A DNS record pointing the gateway hostname at a public IP you
  control, OR an IP-aware Service annotation (e.g.
  `service.beta.kubernetes.io/aws-load-balancer-eip-allocations`).

In the **core** UI, create the agent (`/admin/agents` → "Deploy an
agent") and copy the generated token — the next step needs it.

### 1.2. Install

```bash
helm upgrade --install oklavier-agent ./oklavier-agent/helm \
  --namespace oklavier-agent --create-namespace \
  --set agent.name="lattes-prod" \
  --set agent.token="<paste-token-from-admin/agents>" \
  --set agent.controlPlane="https://oklavier.example.com" \
  --set agent.region="lattes" \
  --set agent.gatewayHostname="gw-lattes.oklavier.example.com" \
  --set gateway.enabled=true \
  --set gateway.hostname="gw-lattes.oklavier.example.com" \
  --set gateway.nginx.service.loadBalancerIP="203.0.113.7" \
  --set gateway.tls.certManager.issuerRef.name="letsencrypt-prod"
```

Within ~30 seconds the agent pod logs:

```
[Enroll] registered gateway gw-lattes.oklavier.example.com (lbip=203.0.113.7) with core
```

…and the admin's `/admin/regions` page lists the agent as
**enrolled**.

### 1.3. Verify the round-trip

From a developer machine in the same NAT egress as a real user:

1. Open a session on a workspace placed on this agent.
2. From the desktop client, hit "Download .rdp".
3. The downloaded file should contain
   `gatewayhostname:s:gw-lattes.oklavier.example.com` — NOT the
   single-gateway fallback.
4. `mstsc` or `xfreerdp` opens with a single password prompt; no
   gateway error.

If the .rdp shows `gateway.example.com` instead, see §3.1.

---

## 2. Rotate the signing key

**When**: suspected key compromise, scheduled annual rotation, or
key drift between the core's encrypted row and the in-cluster Secret
(rare — usually means someone hand-edited the Secret).

The agent reads the key from a Helm-managed `Secret` named
`oklavier-agent-gateway-key`. The Secret is annotated
`helm.sh/resource-policy: keep` so `helm uninstall` does NOT drop it.
That's intentional — see the comment at the top of
[`helm/templates/gateway-key-secret.yaml`](../../oklavier-agent/helm/templates/gateway-key-secret.yaml).

### 2.1. Rotate

In the target region's cluster:

```bash
# Delete the existing Secret. Helm will regenerate it on the next
# upgrade because the lookup() returns nothing.
kubectl -n oklavier-agent delete secret oklavier-agent-gateway-key

# Force a helm re-render. Agent + rdpgw pods restart and read the new key.
helm upgrade oklavier-agent ./oklavier-agent/helm --reuse-values

# Restart the agent so it picks up the new key and re-enrolls with
# the core (rdpgw picks it up automatically on the next pod recycle).
kubectl -n oklavier-agent rollout restart deploy/oklavier-agent
kubectl -n oklavier-agent rollout restart deploy/oklavier-agent-rdpgw
```

Within ~30 s the agent re-enrolls, the core encrypts and overwrites
`agent.gateway_signing_key_enc` for this row, and `/admin/regions`
shows `state=ready` again.

### 2.2. Blast radius during rotation

For ~5 minutes after rotation, any **in-flight** PAA token minted
just before the rotation is still verifiable by the OLD key — but
only if an old rdpgw pod is still around. Recreate strategy on the
Deployment kills old pods immediately, so the practical window is
seconds. Users mid-RDP get disconnected and reconnect (mstsc
auto-retries the gateway handshake).

---

## 3. Debug a failing tunnel

### 3.1. `.rdp` carries the legacy `gateway.example.com`

Symptom: downloaded .rdp has the placeholder hostname, NOT the
regional one you configured.

Likely cause: the **session's** agent has not enrolled yet, OR the
`agent.gateway_hostname` column is empty.

Diagnose, in the core's database:

```sql
SELECT id, name, region, gateway_hostname, gateway_state
FROM agent WHERE id = '<agent-uuid-from-session>';
```

If `gateway_hostname IS NULL` or `gateway_state = 'pending'`, the
agent never POSTed `/api/agent/enroll`. Check the agent pod logs for
`[Enroll]` lines; the most common cause is missing
`OKLAVIER_GATEWAY_HOSTNAME` env (forgot the helm value).

### 3.2. mstsc connects to the gateway but errors with "PAA invalid"

Symptom: `mstsc` reaches the public gateway hostname but the tunnel
handshake fails. rdpgw logs show one of:

  - `"PAA token signature invalid"` → key mismatch.
  - `"client IP mismatch"` → the user's WAN IP changed between the
    .rdp fetch and the connect (mobile network handoff, VPN
    reconnect, NAT pool churn). Re-download the .rdp.

For the signature-invalid case, compare:

```bash
# Key the rdpgw pod is verifying with
kubectl -n oklavier-agent exec deploy/oklavier-agent-rdpgw -- env | grep PAATOKENSIGNINGKEY

# Key the agent uploaded (matches the Secret)
kubectl -n oklavier-agent get secret oklavier-agent-gateway-key -o jsonpath='{.data.key}' | base64 -d
```

…and the core's stored key (decrypt in a `psql` session):

```sql
SELECT pgp_sym_decrypt(decode(gateway_signing_key_enc, 'base64'), :'enc_key')
FROM agent WHERE id = '<agent-uuid>';
```

All three must match byte-for-byte. If they don't, follow §2 to
rotate.

### 3.3. cert-manager Certificate stuck in "Issuing"

Symptom: gateway-nginx pod is healthy but the LoadBalancer 443
returns the default `Kubernetes Ingress Controller Fake Certificate`
(or refuses connections).

Likely cause: HTTP-01 challenge can't reach the gateway pod because
the LB IP is wrong, the DNS record points elsewhere, or port 80 is
firewalled.

Diagnose:

```bash
kubectl -n oklavier-agent describe certificate oklavier-agent-gateway
kubectl -n oklavier-agent describe order  # cert-manager creates these
kubectl -n oklavier-agent describe challenge
```

The `challenge` resource shows the exact ACME error. The two
common ones:

  - `Could not connect to <gateway-hostname>:80` — open port 80 in
    your cloud SG / firewall.
  - `404 not found` for `/.well-known/acme-challenge/<token>` —
    something else is fronting your hostname (an old Ingress?).
    Check DNS resolves to the LB IP you set in
    `gateway.nginx.service.loadBalancerIP`.

### 3.4. Agent enrollment loop never succeeds

Symptom: agent pod logs repeat `[Enroll] failed: ... (retry in 30s)`
indefinitely.

Run through this checklist:

  - `OKLAVIER_CONTROL_PLANE` reachable from the agent's pod (e.g.
    `kubectl exec deploy/oklavier-agent -- wget -O- $OKLAVIER_CONTROL_PLANE/api/health`)?
  - The core has been upgraded to the MR-GW build (commit
    `9dfd0b4` or later) — older cores return 404 on
    `/api/agent/enroll`.
  - `OKLAVIER_AGENT_TOKEN` matches the row in the `agent` table
    (paste the token from `/admin/agents` again).
  - `gateway_signing_key` decoded length is exactly 32 — visible in
    the API log; if it's not, the Secret was hand-edited to a
    non-`randAlphaNum 32` value.

---

## 4. Reference: Helm values cheatsheet

```yaml
agent:
  name: lattes-prod
  region: lattes
  controlPlane: https://oklavier.example.com
  gatewayHostname: gw-lattes.oklavier.example.com   # must match gateway.hostname
  gatewayLoadbalancerIP: ""                          # informational only

gateway:
  enabled: true
  hostname: gw-lattes.oklavier.example.com
  rdpgw:
    image:
      repository: ghcr.io/enzoamate/oklavier-rdpgw
      tag: preview-1
  nginx:
    service:
      type: LoadBalancer
      loadBalancerIP: 203.0.113.7   # pin so cert-manager keeps working
  tls:
    enabled: true
    secretName: oklavier-agent-gateway-tls
    certManager:
      enabled: true
      issuerRef:
        name: letsencrypt-prod
        kind: ClusterIssuer
```
