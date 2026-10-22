// Package lanaddr picks the address a host shares with teammates on the LAN.
package lanaddr

import (
	"errors"
	"net"
	"slices"
	"strings"
)

// Candidate is one IPv4 address of a network interface.
type Candidate struct {
	IP        net.IP
	Interface string
	Private   bool // RFC 1918, reachable on a typical office or home LAN
	Virtual   bool // WSL, Hyper-V, Docker, VM or VPN adapter; usually not what teammates can reach
}

// virtualNames are interface name fragments of adapters teammates can't reach.
var virtualNames = []string{"vethernet", "wsl", "hyper-v", "docker", "virtualbox", "vmware", "vboxnet", "br-", "veth", "virbr", "utun", "zerotier", "tailscale", "loopback"}

// Candidates lists the IPv4 addresses of interfaces that are up.
func Candidates() ([]Candidate, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok || ipnet.IP.To4() == nil || ipnet.IP.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, Candidate{IP: ipnet.IP.To4(), Interface: iface.Name, Private: ipnet.IP.IsPrivate(), Virtual: isVirtual(iface.Name)})
		}
	}
	return out, nil
}

func isVirtual(name string) bool {
	lower := strings.ToLower(name)
	return slices.ContainsFunc(virtualNames, func(v string) bool { return strings.Contains(lower, v) })
}

// ErrNoLAN means no usable address was found; pass --listen explicitly.
var ErrNoLAN = errors.New("no LAN address found; pass --listen with the address teammates should use")

// Pick prefers a private address on a physical adapter, then any private
// address, then anything else.
func Pick(cands []Candidate) (Candidate, error) {
	rank := func(c Candidate) int {
		switch {
		case c.Private && !c.Virtual:
			return 0
		case c.Private:
			return 1
		case !c.Virtual:
			return 2
		default:
			return 3
		}
	}
	if len(cands) == 0 {
		return Candidate{}, ErrNoLAN
	}
	best := slices.MinFunc(cands, func(a, b Candidate) int { return rank(a) - rank(b) })
	return best, nil
}
