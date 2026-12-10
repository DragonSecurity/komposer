// Package firewall manages the host's inbound firewall with nftables.
//
// komposer owns exactly one table, `inet komposer`, and replaces it atomically.
// It never flushes the ruleset or touches tables it does not own (Docker's,
// the distro firewall's). That still works because in nftables a drop in any
// base chain is final, so komposer's chains can refuse traffic without
// editing anyone else's.
package firewall

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
)

// Limits keep a policy small enough that nft loads it quickly (spec R11).
const (
	MaxRules          = 256
	MaxSourcesPerRule = 64
)

// Protocols and actions.
const (
	ProtoTCP  = "tcp"
	ProtoUDP  = "udp"
	ProtoBoth = "both"

	Accept = "accept"
	Drop   = "drop"
)

// DescriptionPattern is the only free text that reaches the ruleset, and only
// inside a quoted comment. It cannot contain quotes, semicolons, braces,
// newlines or `$` (spec R1).
const DescriptionPattern = `^[A-Za-z0-9 _.,:/()+-]{0,64}$`

var descriptionRe = regexp.MustCompile(DescriptionPattern)

// ErrInvalid marks a policy that failed validation.
var ErrInvalid = errors.New("invalid firewall policy")

// Policy is the operator's draft: what komposer renders and applies.
type Policy struct {
	Enabled         bool   `json:"enabled" doc:"When false, applying removes komposer's table and leaves the host firewall as it was"`
	DefaultPolicy   string `json:"defaultPolicy" enum:"accept,drop" doc:"What happens to inbound traffic no rule matches"`
	FilterPublished bool   `json:"filterPublished" doc:"Also apply the rules to container ports published by Docker, which otherwise bypass the host's input rules"`
	AllowPing       bool   `json:"allowPing" doc:"Answer ICMP echo (ping), rate-limited"`
	SSHPort         int    `json:"sshPort" minimum:"1" maximum:"65535" doc:"Checked before every apply so a rule set cannot lock you out"`
	ConfirmSeconds  int    `json:"confirmSeconds" minimum:"15" maximum:"600" doc:"How long you have to confirm an apply before it is rolled back"`
	Rules           []Rule `json:"rules" maxItems:"256" doc:"Evaluated top to bottom; the first match wins"`
}

// Rule matches inbound traffic by protocol, destination port and source.
type Rule struct {
	Description string   `json:"description" maxLength:"64" pattern:"^[A-Za-z0-9 _.,:/()+-]{0,64}$"`
	Protocol    string   `json:"protocol" enum:"tcp,udp,both"`
	PortFrom    int      `json:"portFrom" minimum:"1" maximum:"65535"`
	PortTo      int      `json:"portTo,omitempty" minimum:"0" maximum:"65535" doc:"End of a port range; 0 or equal to portFrom for a single port"`
	Sources     []string `json:"sources" maxItems:"64" doc:"Addresses or CIDR prefixes, IPv4 or IPv6; empty matches any source"`
	Action      string   `json:"action" enum:"accept,drop"`
	Enabled     bool     `json:"enabled"`
}

// DefaultPolicy is the starting draft: disabled, and if enabled as-is it
// would allow SSH and web traffic and drop the rest.
func DefaultPolicy() Policy {
	return Policy{
		Enabled:         false,
		DefaultPolicy:   Drop,
		FilterPublished: true,
		AllowPing:       true,
		SSHPort:         22,
		ConfirmSeconds:  60,
		Rules: []Rule{
			{Description: "SSH", Protocol: ProtoTCP, PortFrom: 22, Action: Accept, Enabled: true, Sources: []string{}},
			{Description: "HTTP", Protocol: ProtoTCP, PortFrom: 80, Action: Accept, Enabled: true, Sources: []string{}},
			{Description: "HTTPS", Protocol: ProtoTCP, PortFrom: 443, Action: Accept, Enabled: true, Sources: []string{}},
		},
	}
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Normalize validates p and returns it with sources in canonical form and
// single ports stored as PortTo == PortFrom. The domain defends itself here,
// whatever the API layer already checked (spec R1, R11).
func Normalize(p Policy) (Policy, error) {
	switch p.DefaultPolicy {
	case Accept, Drop:
	default:
		return p, invalid("defaultPolicy must be accept or drop")
	}
	if p.SSHPort < 1 || p.SSHPort > 65535 {
		return p, invalid("sshPort must be 1-65535")
	}
	if p.ConfirmSeconds < 15 || p.ConfirmSeconds > 600 {
		return p, invalid("confirmSeconds must be 15-600")
	}
	if len(p.Rules) > MaxRules {
		return p, invalid("at most %d rules", MaxRules)
	}
	out := p
	out.Rules = make([]Rule, len(p.Rules))
	for i, r := range p.Rules {
		n, err := normalizeRule(r)
		if err != nil {
			return p, invalid("rule %d: %v", i+1, err)
		}
		out.Rules[i] = n
	}
	return out, nil
}

func normalizeRule(r Rule) (Rule, error) {
	if !descriptionRe.MatchString(r.Description) {
		return r, fmt.Errorf("description may only use letters, digits, spaces and _ . , : / ( ) + - (max 64)")
	}
	switch r.Protocol {
	case ProtoTCP, ProtoUDP, ProtoBoth:
	default:
		return r, fmt.Errorf("protocol must be tcp, udp or both")
	}
	switch r.Action {
	case Accept, Drop:
	default:
		return r, fmt.Errorf("action must be accept or drop")
	}
	if r.PortFrom < 1 || r.PortFrom > 65535 {
		return r, fmt.Errorf("port must be 1-65535")
	}
	if r.PortTo == 0 {
		r.PortTo = r.PortFrom
	}
	if r.PortTo < r.PortFrom || r.PortTo > 65535 {
		return r, fmt.Errorf("port range end must be between %d and 65535", r.PortFrom)
	}
	if len(r.Sources) > MaxSourcesPerRule {
		return r, fmt.Errorf("at most %d sources", MaxSourcesPerRule)
	}
	srcs := make([]string, 0, len(r.Sources))
	seen := map[string]bool{}
	for _, s := range r.Sources {
		pfx, err := parseSource(s)
		if err != nil {
			return r, err
		}
		if c := pfx.String(); !seen[c] {
			seen[c] = true
			srcs = append(srcs, c)
		}
	}
	r.Sources = srcs
	return r, nil
}

// parseSource accepts an address or CIDR prefix. What gets rendered is the
// parsed value, never the input string.
func parseSource(s string) (netip.Prefix, error) {
	if pfx, err := netip.ParsePrefix(s); err == nil {
		return pfx.Masked(), nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("source %q is not an IP address or CIDR prefix", s)
	}
	if addr.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("source %q: zoned addresses are not supported", s)
	}
	return netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()), nil
}

func (r Rule) covers(proto string, port int) bool {
	if r.Protocol != ProtoBoth && r.Protocol != proto {
		return false
	}
	to := r.PortTo
	if to == 0 {
		to = r.PortFrom
	}
	return port >= r.PortFrom && port <= to
}
