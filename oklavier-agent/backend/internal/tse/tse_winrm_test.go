package tse

import "testing"

// TestCountActiveSessions guards the heartbeat against a qwinsta output
// drift. The exact column layout has been stable across Windows Server
// 2012 → 2025 (it's a 30-year-old utility) but we still tokenize rather
// than hard-pin column offsets — this test pins both the typical and
// the edge cases.
func TestCountActiveSessions(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{
			name: "two active sessions, mixed states",
			// Realistic qwinsta output. Indentation is preserved on
			// purpose so a future "let's strings.TrimSpace this" change
			// surfaces immediately.
			in: ` SESSIONNAME       USERNAME                 ID  STATE   TYPE        DEVICE
 services                                    0  Disc
 console                                     1  Conn
 rdp-tcp#42        ok_a1b2_alice             3  Active  rdpwd
 rdp-tcp#43        ok_c3d4_bob               4  Active  rdpwd
 rdp-tcp                                  65536  Listen`,
			want: 2,
		},
		{
			name: "header-only / empty pool",
			in:   ` SESSIONNAME       USERNAME                 ID  STATE   TYPE        DEVICE`,
			want: 0,
		},
		{
			name: "disconnected sessions don't count",
			// A disconnected session still holds a profile + a CAL on
			// the licensing side, but qwinsta marks it `Disc` and we
			// don't bill it as active capacity for allocation. Phase 3
			// will surface idle-disconnect cleanup separately.
			in: ` SESSIONNAME       USERNAME                 ID  STATE   TYPE        DEVICE
                   ok_a1b2_alice             3  Disc
                   ok_c3d4_bob               4  Disc`,
			want: 0,
		},
		{
			name: "case-sensitive: 'active' (lowercase) does NOT match",
			// qwinsta always emits "Active" with capital A. A future
			// Windows version that lowercases it would force us to
			// revisit — making the test fail is the right signal.
			in: ` SESSIONNAME       USERNAME                 ID  STATE   TYPE        DEVICE
 rdp-tcp#42        alice                     3  active  rdpwd`,
			want: 0,
		},
		{
			name: "trailing blank lines tolerated",
			in: ` SESSIONNAME       USERNAME                 ID  STATE   TYPE        DEVICE
 rdp-tcp#42        alice                     3  Active  rdpwd

`,
			want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := countActiveSessions(tc.in)
			if got != tc.want {
				t.Errorf("countActiveSessions = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestSplitVMAddress covers the host/port/https inference. The 5986
// auto-https rule is a real footgun — without it, an admin who set
// "rds-01:5986" on the chart would silently get a plaintext WinRM
// connection that would then hard-fail with TLS errors.
func TestSplitVMAddress(t *testing.T) {
	t.Setenv("OKLAVIER_TSE_WINRM_HTTPS", "")

	host, port, https, err := splitVMAddress("rds-01.local")
	if err != nil || host != "rds-01.local" || port != 5985 || https {
		t.Errorf("default: got (%q,%d,%v,%v); want (rds-01.local,5985,false,nil)", host, port, https, err)
	}

	host, port, https, err = splitVMAddress("rds-01.local:5986")
	if err != nil || host != "rds-01.local" || port != 5986 || !https {
		t.Errorf("explicit 5986: got (%q,%d,%v,%v); want (rds-01.local,5986,true,nil)", host, port, https, err)
	}

	t.Setenv("OKLAVIER_TSE_WINRM_HTTPS", "1")
	host, port, https, err = splitVMAddress("rds-01.local")
	if err != nil || host != "rds-01.local" || port != 5986 || !https {
		t.Errorf("https env: got (%q,%d,%v,%v); want (rds-01.local,5986,true,nil)", host, port, https, err)
	}
}
