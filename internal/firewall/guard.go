package firewall

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// Severity of a guard finding.
const (
	Block = "block" // Apply is refused unless forced
	Warn  = "warn"
)

// Finding is one lockout risk the guard found.
type Finding struct {
	Severity string `json:"severity" enum:"block,warn"`
	Message  string `json:"message"`
}

// GuardPort is a TCP port the operator must not lose, such as SSH.
type GuardPort struct {
	Port  int
	Label string
}

// Check walks the rules in order, as nftables will, for each guarded port. A
// port that nothing allows from everywhere, with drop as the default, blocks
// the apply. A port only allowed from some sources is a warning, because
// komposer cannot know where the operator connects from (spec R3).
func Check(p Policy, guarded []GuardPort) []Finding {
	if !p.Enabled {
		return nil
	}
	var out []Finding
	for _, g := range guarded {
		out = append(out, checkPort(p, g)...)
	}
	return out
}

func checkPort(p Policy, g GuardPort) []Finding {
	name := fmt.Sprintf("%s (%d/tcp)", g.Label, g.Port)
	var limited []string
	for i, r := range p.Rules {
		if !r.Enabled || !r.covers(ProtoTCP, g.Port) {
			continue
		}
		if len(r.Sources) > 0 {
			if r.Action == Accept {
				limited = append(limited, r.Sources...)
			}
			continue
		}
		if r.Action == Drop {
			return []Finding{{Block, fmt.Sprintf("rule %d drops %s from everywhere; you would lose access to it", i+1, name)}}
		}
		return nil // allowed from anywhere before any blanket drop
	}
	if p.DefaultPolicy == Accept {
		return nil
	}
	if len(limited) > 0 {
		return []Finding{{Warn, fmt.Sprintf("%s is only reachable from %s; make sure you are connecting from there", name, strings.Join(limited, ", "))}}
	}
	return []Finding{{Block, fmt.Sprintf("no rule allows %s and the default policy is drop; you would lose access to it", name)}}
}

// Blocking reports whether any finding blocks an apply.
func Blocking(fs []Finding) []string {
	var msgs []string
	for _, f := range fs {
		if f.Severity == Block {
			msgs = append(msgs, f.Message)
		}
	}
	return msgs
}

// ListenGuard returns the guard port for komposer's own listen address, or
// nothing when the firewall cannot cut komposer off:
//   - a loopback address is never filtered;
//   - an address on a Docker bridge (komposer behind the root stack's proxy)
//     is only reachable through that bridge, whose traffic the ruleset always
//     accepts, and never from outside.
//
// ifaceOf maps an address to the name of the interface that holds it ("" if
// none); production passes the host's interfaces, tests a fake.
func ListenGuard(listen string, ifaceOf func(netip.Addr) string) []GuardPort {
	host, portStr, err := net.SplitHostPort(listen)
	if err != nil {
		return nil
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil
	}
	if host == "localhost" {
		return nil
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsLoopback() || IsContainerIface(ifaceOf(ip.Unmap())) {
			return nil
		}
	}
	return []GuardPort{{Port: port, Label: "komposer API"}}
}

// HostIfaceOf finds which of this host's interfaces holds addr.
func HostIfaceOf(addr netip.Addr) string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if pfx, err := netip.ParsePrefix(a.String()); err == nil && pfx.Addr().Unmap() == addr {
				return ifc.Name
			}
		}
	}
	return ""
}
