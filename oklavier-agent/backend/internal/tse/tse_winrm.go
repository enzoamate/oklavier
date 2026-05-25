// WinRM-based TSE host probe (issue #47, Phase 1.WinRM).
//
// Opt-in. Default Driver.probe is ProbeStub (returns 0). Set the env
// `OKLAVIER_TSE_PROBE=winrm` to switch to the real probe — see
// tse.New for the wiring. WinRM credentials come from env so they're
// not baked into the chart values:
//
//	OKLAVIER_TSE_WINRM_USER     (e.g. "Administrator")
//	OKLAVIER_TSE_WINRM_PASSWORD (the admin password — Helm Secret in prod)
//	OKLAVIER_TSE_WINRM_HTTPS    ("1" → port 5986 over HTTPS, default "" → 5985 plain)
//
// We deliberately use Administrator-grade credentials for the probe
// because qwinsta lists *every* user's session. Phase 1.WinRM does
// NOT yet wire account provisioning (New-LocalUser); that goes in
// Phase 1.WinRM.account-create.
package tse

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/masterzen/winrm"
)

// ProbeWinRM returns the count of ACTIVE Windows sessions on the host.
// Parses `qwinsta /server:<host>` output, matching rows whose state
// column is `Active` (case-insensitive). Returns an error if the WinRM
// call fails, which the caller handles by treating it as sessions=0 +
// log line (see Driver.beat).
//
// Output sample from qwinsta:
//
//	SESSIONNAME       USERNAME                 ID  STATE   TYPE        DEVICE
//	services                                    0  Disc
//	console                                     1  Conn
//	rdp-tcp#42        ok_a1b2_alice             3  Active  rdpwd
//	rdp-tcp                                  65536  Listen
//
// We count rows with state "Active" only — Disc / Conn / Listen
// shouldn't consume a CAL slot.
func ProbeWinRM(h Host) (int, error) {
	user, pw := os.Getenv("OKLAVIER_TSE_WINRM_USER"), os.Getenv("OKLAVIER_TSE_WINRM_PASSWORD")
	if user == "" || pw == "" {
		return 0, fmt.Errorf("OKLAVIER_TSE_WINRM_USER + OKLAVIER_TSE_WINRM_PASSWORD must be set")
	}
	host, port, https, err := splitVMAddress(h.VMAddress)
	if err != nil {
		return 0, err
	}
	ep := winrm.NewEndpoint(host, port, https, true /* insecure cert */, nil, nil, nil, 10*time.Second)
	c, err := winrm.NewClient(ep, user, pw)
	if err != nil {
		return 0, fmt.Errorf("winrm client: %w", err)
	}

	// `qwinsta /server:localhost` because we're already executing
	// inside the host — no double-hop needed. The /server flag works
	// whether we hit it via localhost or via its public name.
	var stdout, stderr strings.Builder
	code, err := c.Run("qwinsta /server:localhost", &stdout, &stderr)
	if err != nil {
		return 0, fmt.Errorf("qwinsta exec: %w", err)
	}
	if code != 0 {
		return 0, fmt.Errorf("qwinsta exit=%d: %s", code, strings.TrimSpace(stderr.String()))
	}
	return countActiveSessions(stdout.String()), nil
}

// countActiveSessions scans qwinsta's text output and returns the
// number of rows whose third-to-last token is "Active". qwinsta's
// columns are space-aligned with variable padding, so a strict regex
// would be fragile; we tokenize, then look for the state column.
func countActiveSessions(raw string) int {
	var n int
	for _, line := range strings.Split(raw, "\n") {
		// Skip the header row.
		if strings.HasPrefix(strings.TrimSpace(line), "SESSIONNAME") {
			continue
		}
		// Look for the "Active" state literal anywhere on the row.
		// qwinsta prints exactly "Active" (case sensitive) in the
		// STATE column — any other state ("Disc", "Conn", "Listen",
		// "Down") doesn't match.
		fields := strings.Fields(line)
		for _, f := range fields {
			if f == "Active" {
				n++
				break
			}
		}
	}
	return n
}

func splitVMAddress(addr string) (host string, port int, https bool, err error) {
	httpsEnv := os.Getenv("OKLAVIER_TSE_WINRM_HTTPS") == "1"
	defaultPort := 5985
	if httpsEnv {
		defaultPort = 5986
	}
	host, portS, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		// No `:port` provided → take the whole string as host.
		return addr, defaultPort, httpsEnv, nil
	}
	p, atoiErr := strconv.Atoi(portS)
	if atoiErr != nil {
		return "", 0, false, fmt.Errorf("invalid port in vm_address %q: %w", addr, atoiErr)
	}
	return host, p, p == 5986 || httpsEnv, nil
}
