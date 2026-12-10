package compose

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Traefik's docker provider builds one global namespace of routers, services
// and middlewares from the labels of every container it watches. When two
// different containers define the same name differently, Traefik discards the
// name everywhere. So one stack reusing "keycloak" as a router name takes down
// the other stack's route too.

var traefikNameKey = regexp.MustCompile(`^traefik\.(http|tcp|udp)\.(routers|services|middlewares)\.([^.]+)\.(.+)$`)

// TraefikName is one router, service or middleware name an owner declares.
type TraefikName struct {
	Kind  string // e.g. "http.routers"
	Name  string
	Owner string // "project/service", or a container name
}

// TraefikRule is a router's rule, used to warn about duplicate hosts.
type TraefikRule struct {
	Router string
	Rule   string
	Owner  string
}

// TraefikClaims reads the names and rules declared in one container's or
// service's labels. Labels are ignored unless traefik.enable=true, matching
// komposer's root proxy (exposedbydefault=false).
func TraefikClaims(owner string, labels map[string]string) ([]TraefikName, []TraefikRule) {
	if !strings.EqualFold(labels["traefik.enable"], "true") {
		return nil, nil
	}
	seen := map[string]bool{}
	var names []TraefikName
	var rules []TraefikRule
	for k, v := range labels {
		m := traefikNameKey.FindStringSubmatch(k)
		if m == nil {
			continue
		}
		kind := m[1] + "." + m[2]
		if !seen[kind+"/"+m[3]] {
			seen[kind+"/"+m[3]] = true
			names = append(names, TraefikName{Kind: kind, Name: m[3], Owner: owner})
		}
		if m[2] == "routers" && m[4] == "rule" {
			rules = append(rules, TraefikRule{Router: m[3], Rule: v, Owner: owner})
		}
	}
	return names, rules
}

// TraefikLint finds router definitions in one service's labels that are
// almost certainly mistakes. The common one: labels split across two router
// names (`routers.app.rule` beside `routers.app-web.tls...`), which creates a
// router with no rule. Traefik then routes it by its default rule,
// Host(`<service>-<project>`), and with a cert resolver attached, asks the
// ACME CA for a certificate for that bogus name on every retry.
//
// These are warnings, not errors: a proxy configured with
// --providers.docker.defaultRule can legitimately leave rules out.
func TraefikLint(service string, labels map[string]string) []string {
	if !strings.EqualFold(labels["traefik.enable"], "true") {
		return nil
	}
	type router struct{ rule, certResolver bool }
	routers := map[string]*router{}
	for k := range labels {
		m := traefikNameKey.FindStringSubmatch(k)
		if m == nil || m[1] != "http" || m[2] != "routers" {
			continue
		}
		r := routers[m[3]]
		if r == nil {
			r = &router{}
			routers[m[3]] = r
		}
		switch m[4] {
		case "rule":
			r.rule = true
		case "tls.certresolver":
			r.certResolver = true
		}
	}
	var withRule []string
	for name, r := range routers {
		if r.rule {
			withRule = append(withRule, name)
		}
	}
	sort.Strings(withRule)
	var out []string
	for name, r := range routers {
		if r.rule {
			continue
		}
		msg := fmt.Sprintf("service %s: traefik router %q has no rule, so Traefik routes it by its default rule (Host(`<service>-<project>`) unless defaultRule is configured)", service, name)
		if r.certResolver {
			msg += ", and its cert resolver will request a certificate for that name"
		}
		if len(withRule) > 0 {
			msg += fmt.Sprintf(". Did you mean to use one router name? The rule is on %q", withRule[0])
		}
		out = append(out, msg)
	}
	sort.Strings(out)
	return out
}

// TraefikConflicts compares this stack's declarations against everything else
// Traefik can see. A name owned by two different owners where at least one is
// ours is a conflict. The same rule on two owners is only a warning, because
// Traefik resolves it by priority rather than dropping the routes.
func TraefikConflicts(ours, others []TraefikName, ourRules, otherRules []TraefikRule) (conflicts, warnings []string) {
	type key struct{ kind, name string }
	owners := map[key]map[string]bool{}
	mine := map[key]bool{}
	add := func(n TraefikName) {
		k := key{n.Kind, n.Name}
		if owners[k] == nil {
			owners[k] = map[string]bool{}
		}
		owners[k][n.Owner] = true
	}
	for _, n := range ours {
		add(n)
		mine[key{n.Kind, n.Name}] = true
	}
	for _, n := range others {
		add(n)
	}
	for k := range mine {
		if len(owners[k]) > 1 {
			conflicts = append(conflicts, fmt.Sprintf("traefik %s %q is declared by more than one service: %s",
				strings.TrimSuffix(k.kind, "s"), k.name, joinSorted(owners[k])))
		}
	}

	byRule := map[string]map[string]bool{}
	for _, r := range append(append([]TraefikRule{}, ourRules...), otherRules...) {
		if byRule[r.Rule] == nil {
			byRule[r.Rule] = map[string]bool{}
		}
		byRule[r.Rule][r.Owner] = true
	}
	warned := map[string]bool{}
	for _, r := range ourRules {
		if len(byRule[r.Rule]) > 1 && !warned[r.Rule] {
			warned[r.Rule] = true
			warnings = append(warnings, fmt.Sprintf("traefik rule %s is also used by: %s; Traefik will send the traffic to only one of them",
				r.Rule, joinSorted(byRule[r.Rule])))
		}
	}
	sort.Strings(conflicts)
	sort.Strings(warnings)
	return conflicts, warnings
}

func joinSorted(set map[string]bool) string {
	s := make([]string, 0, len(set))
	for k := range set {
		s = append(s, k)
	}
	sort.Strings(s)
	return strings.Join(s, ", ")
}

// ServiceLabels returns each service's labels from normalized compose config.
func ServiceLabels(normalized []byte) (map[string]map[string]string, error) {
	var p struct {
		Services map[string]struct {
			Labels map[string]string `json:"labels"`
		} `json:"services"`
	}
	if err := json.Unmarshal(normalized, &p); err != nil {
		return nil, fmt.Errorf("decode normalized compose config: %w", err)
	}
	out := make(map[string]map[string]string, len(p.Services))
	for name, s := range p.Services {
		out[name] = s.Labels
	}
	return out, nil
}

// LabeledContainer is a running container Traefik would watch.
type LabeledContainer struct {
	Name    string
	Project string // empty for containers not started by compose
	Service string
	Labels  map[string]string
}

// Owner identifies the container the way conflict messages report it.
func (c LabeledContainer) Owner() string {
	if c.Project != "" {
		return c.Project + "/" + c.Service
	}
	return c.Name
}

// TraefikContainers lists running containers that have traefik.enable=true.
func (r *Runner) TraefikContainers(ctx context.Context) ([]LabeledContainer, error) {
	ids, err := r.output(ctx, "ps", "-q", "--filter", "label=traefik.enable=true")
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(string(ids))
	if len(fields) == 0 {
		return nil, nil
	}
	out, err := r.output(ctx, append([]string{"inspect"}, fields...)...)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Name   string
		Config struct{ Labels map[string]string }
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("decode docker inspect: %w", err)
	}
	cs := make([]LabeledContainer, 0, len(raw))
	for _, c := range raw {
		cs = append(cs, LabeledContainer{
			Name:    strings.TrimPrefix(c.Name, "/"),
			Project: c.Config.Labels["com.docker.compose.project"],
			Service: c.Config.Labels["com.docker.compose.service"],
			Labels:  c.Config.Labels,
		})
	}
	return cs, nil
}
