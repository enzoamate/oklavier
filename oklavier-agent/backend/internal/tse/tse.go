// Package tse drives the Oklavier-agent side of the TSE multi-user
// pool (issue #47, Phase 1). For each TSE host the agent is
// configured to monitor, it runs a 5-second loop that:
//
//  1. Asks the host how many active Windows sessions it has via
//     `qwinsta /server:<host>` (over WinRM in production; stubbed in
//     Phase 1 so the orchestration can ship before the WinRM dep
//     does — see ProbeStub vs the real Probe in tse_winrm.go on
//     the Phase 1.1 milestone).
//  2. POSTs the count to ${CORE_URL}/api/agent/tse/heartbeat with
//     X-Agent-Token so the core's allocator can keep tse_pool_host
//     fresh and pick the least-loaded host on session-create.
//
// Account provisioning (New-LocalUser / Set-LocalUser) and per-session
// logoff (logoff <id>) live alongside in the same package once the
// WinRM transport lands. Phase 1 wires only the heartbeat path.
//
// Config: OKLAVIER_TSE_HOSTS is a comma-separated list of
// `<host_id>=<vm_address>` pairs, where host_id is the UUID emitted by
// the core's POST /api/admin/tse/hosts/register, and vm_address is the
// hostname:port the agent reaches over WinRM (5985/5986). Empty env
// means "this agent does not run any TSE hosts" — the loop never
// starts.
package tse

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

// Host is one TSE host this agent is responsible for monitoring.
type Host struct {
	ID        string // UUID minted by the core
	VMAddress string // e.g. "rds-01.lattes.internal:5985"
}

// Driver manages the heartbeat loop for every TSE host on this agent.
type Driver struct {
	controlPlane string
	token        string
	httpClient   *http.Client
	hosts        []Host
	probe        func(Host) (int, error) // pluggable so tests don't hit WinRM
}

// New parses OKLAVIER_TSE_HOSTS, falling back to an empty driver when
// the env is unset. Returns nil if no hosts are configured so callers
// can skip the goroutine spawn.
func New(controlPlane, token string, client *http.Client) *Driver {
	raw := strings.TrimSpace(os.Getenv("OKLAVIER_TSE_HOSTS"))
	if raw == "" {
		return nil
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}

	var hosts []Host
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.SplitN(entry, "=", 2)
		if len(parts) != 2 {
			log.Printf("[TSE] skipping malformed OKLAVIER_TSE_HOSTS entry %q (want <host_id>=<vm_address>)", entry)
			continue
		}
		hosts = append(hosts, Host{
			ID:        strings.TrimSpace(parts[0]),
			VMAddress: strings.TrimSpace(parts[1]),
		})
	}
	if len(hosts) == 0 {
		return nil
	}
	// Probe selection: `winrm` lights up the real qwinsta-based count
	// in tse_winrm.go; anything else (or unset) keeps the stub. The
	// stub is the safe default — without it a misconfigured agent
	// would tombstone every host on first boot when WinRM creds are
	// missing.
	probeFn := ProbeStub
	if strings.EqualFold(os.Getenv("OKLAVIER_TSE_PROBE"), "winrm") {
		probeFn = ProbeWinRM
		log.Printf("[TSE] probe=winrm — using qwinsta over WinRM (requires OKLAVIER_TSE_WINRM_USER + OKLAVIER_TSE_WINRM_PASSWORD)")
	}
	return &Driver{
		controlPlane: controlPlane,
		token:        token,
		httpClient:   client,
		hosts:        hosts,
		probe:        probeFn,
	}
}

// Start launches one heartbeat goroutine per host. Non-blocking.
func (d *Driver) Start() {
	for _, h := range d.hosts {
		go d.runHostLoop(h)
	}
	log.Printf("[TSE] driver started for %d host(s)", len(d.hosts))
}

func (d *Driver) runHostLoop(h Host) {
	// First heartbeat right away so the core sees us in the freshness
	// window before the allocator gets a chance to time us out.
	d.beat(h)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		d.beat(h)
	}
}

func (d *Driver) beat(h Host) {
	sessions, err := d.probe(h)
	if err != nil {
		log.Printf("[TSE] probe %s (%s) failed: %v — sending sessions=0 anyway", h.ID, h.VMAddress, err)
		// Send a heartbeat with sessions=0 to bump last_heartbeat_at
		// rather than going silent — silence is interpreted as a dead
		// host. A WinRM blip is recoverable; a tombstone in the allocator
		// pulls real users off the pool unnecessarily.
		sessions = 0
	}
	body, _ := json.Marshal(map[string]any{
		"host_id":  h.ID,
		"sessions": sessions,
	})
	req, err := http.NewRequest("POST", d.controlPlane+"/api/agent/tse/heartbeat", bytes.NewReader(body))
	if err != nil {
		log.Printf("[TSE] build request for %s: %v", h.ID, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agent-Token", d.token)
	resp, err := d.httpClient.Do(req)
	if err != nil {
		log.Printf("[TSE] heartbeat %s: %v", h.ID, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Printf("[TSE] heartbeat %s rejected (%d)", h.ID, resp.StatusCode)
	}
}

// ProbeStub returns a fixed zero count. It's the Phase 1 placeholder
// for the real WinRM-based probe that runs `qwinsta /server:<vm>` and
// counts ACTIVE rows. The orchestration end-to-end works with the stub
// (heartbeat keeps the host row fresh, allocator picks it because
// current_sessions stays at 0), so Phase 1.1 can land WinRM without
// any wiring changes to the agent's main entrypoint.
//
// To swap it in, set Driver.probe = ProbeWinRM (defined in
// tse_winrm.go on Phase 1.1).
func ProbeStub(_ Host) (int, error) {
	return 0, nil
}
