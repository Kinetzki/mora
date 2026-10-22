package lanaddr

import (
	"net"
	"testing"
)

func TestPick(t *testing.T) {
	wsl := Candidate{IP: net.IPv4(172, 25, 160, 1), Interface: "vEthernet (WSL)", Private: true, Virtual: true}
	wifi := Candidate{IP: net.IPv4(192, 168, 1, 20), Interface: "Wi-Fi", Private: true}
	tailscale := Candidate{IP: net.IPv4(100, 101, 102, 103), Interface: "Tailscale", Virtual: true}
	public := Candidate{IP: net.IPv4(203, 0, 113, 5), Interface: "eth0"}
	tests := []struct {
		name  string
		cands []Candidate
		want  string
	}{
		{name: "physical private wins over WSL", cands: []Candidate{wsl, wifi, tailscale}, want: "192.168.1.20"},
		{name: "private virtual over public", cands: []Candidate{public, wsl}, want: "172.25.160.1"},
		{name: "physical public over VPN", cands: []Candidate{tailscale, public}, want: "203.0.113.5"},
		{name: "only a VPN", cands: []Candidate{tailscale}, want: "100.101.102.103"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Pick(tt.cands)
			if err != nil || got.IP.String() != tt.want {
				t.Fatalf("Pick = %v, %v; want %s", got.IP, err, tt.want)
			}
		})
	}
	if _, err := Pick(nil); err != ErrNoLAN {
		t.Fatalf("Pick(nil) err = %v", err)
	}
}

func TestIsVirtual(t *testing.T) {
	for name, want := range map[string]bool{
		"vEthernet (WSL (Hyper-V firewall))": true,
		"docker0":                            true,
		"br-1a2b3c":                          true,
		"Wi-Fi":                              false,
		"Ethernet 2":                         false,
		"en0":                                false,
	} {
		if got := isVirtual(name); got != want {
			t.Errorf("isVirtual(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestCandidatesRuns(t *testing.T) {
	cands, err := Candidates()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cands {
		if c.IP.To4() == nil || c.IP.IsLoopback() {
			t.Errorf("unexpected candidate %+v", c)
		}
	}
}
