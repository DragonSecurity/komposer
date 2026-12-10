package compose

import (
	"strings"
	"testing"
)

func TestTraefikClaimsNeedEnable(t *testing.T) {
	names, _ := TraefikClaims("p/web", map[string]string{"traefik.http.routers.x.rule": "Host(`a`)"})
	if len(names) != 0 {
		t.Fatalf("claimed names without traefik.enable: %v", names)
	}
}

func TestTraefikConflicts(t *testing.T) {
	ours, ourRules := TraefikClaims("komposer-new/web", map[string]string{
		"traefik.enable":                                         "true",
		"traefik.http.routers.keycloak.rule":                     "Host(`sso.example.com`)",
		"traefik.http.services.new-web.loadbalancer.server.port": "8080",
	})
	others, otherRules := TraefikClaims("komposer-keycloak/web", map[string]string{
		"traefik.enable":                     "true",
		"traefik.http.routers.keycloak.rule": "Host(`sso.example.com`)",
	})

	conflicts, warnings := TraefikConflicts(ours, others, ourRules, otherRules)
	if len(conflicts) != 1 || !strings.Contains(conflicts[0], `router "keycloak"`) ||
		!strings.Contains(conflicts[0], "komposer-keycloak/web") {
		t.Fatalf("conflicts = %v", conflicts)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "sso.example.com") {
		t.Fatalf("warnings = %v", warnings)
	}
}

func TestTraefikSameOwnerIsNotAConflict(t *testing.T) {
	// Several containers of one service (replicas), or the same service seen
	// twice, legitimately share their router definition.
	n, r := TraefikClaims("p/web", map[string]string{"traefik.enable": "true", "traefik.http.routers.app.rule": "Host(`a`)"})
	conflicts, warnings := TraefikConflicts(n, n, r, r)
	if len(conflicts) != 0 || len(warnings) != 0 {
		t.Fatalf("conflicts=%v warnings=%v", conflicts, warnings)
	}
}

func TestParseWarnings(t *testing.T) {
	stderr := `time="2026-12-03T09:24:31Z" level=warning msg="The \"POSTGRES_USER\" variable is not set. Defaulting to a blank string."
some other line
`
	w := parseWarnings(stderr)
	if len(w) != 2 || w[0] != `The "POSTGRES_USER" variable is not set. Defaulting to a blank string.` || w[1] != "some other line" {
		t.Fatalf("warnings = %q", w)
	}
}

// The labels from a real incident: the rule sat on "keycloak" while TLS and
// the cert resolver sat on "keycloak-web", so Let's Encrypt was asked for
// "web-komposer-keycloak".
func TestTraefikLintSplitRouterNames(t *testing.T) {
	w := TraefikLint("web", map[string]string{
		"traefik.enable":                                              "true",
		"traefik.http.routers.keycloak.rule":                          "Host(`sso.example.com`)",
		"traefik.http.routers.keycloak-web.entrypoints":               "websecure",
		"traefik.http.routers.keycloak-web.tls.certresolver":          "le",
		"traefik.http.services.keycloak-web.loadbalancer.server.port": "8080",
	})
	if len(w) != 1 || !strings.Contains(w[0], `"keycloak-web" has no rule`) ||
		!strings.Contains(w[0], "certificate") || !strings.Contains(w[0], `The rule is on "keycloak"`) {
		t.Fatalf("warnings = %q", w)
	}
}

func TestTraefikLintConsistentRouter(t *testing.T) {
	w := TraefikLint("web", map[string]string{
		"traefik.enable":                                     "true",
		"traefik.http.routers.keycloak-web.rule":             "Host(`sso.example.com`)",
		"traefik.http.routers.keycloak-web.entrypoints":      "websecure",
		"traefik.http.routers.keycloak-web.tls.certresolver": "le",
	})
	if len(w) != 0 {
		t.Fatalf("warnings = %q", w)
	}
}
