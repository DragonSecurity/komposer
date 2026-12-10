package compose

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestParseExtension(t *testing.T) {
	ext, err := ParseExtension([]byte("services: {web: {image: nginx}}\nx-komposer:\n  expose: [web]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ext.Expose) != 1 || ext.Expose[0] != "web" {
		t.Fatalf("expose = %v", ext.Expose)
	}
}

func TestOverlayKeepsExistingNetworks(t *testing.T) {
	normalized := []byte(`{"services":{
		"web":{"networks":{"default":null,"backend":{}}},
		"db":{"networks":{"default":null}}
	}}`)
	out, err := Overlay(OverlayOptions{Ext: Extension{Expose: []string{"web"}}, Network: "komposer"}, normalized)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Networks map[string]struct {
			External bool
			Name     string
		}
		Services map[string]struct {
			Networks map[string]any
		}
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if n := doc.Networks[SharedNetworkKey]; !n.External || n.Name != "komposer" {
		t.Fatalf("shared network = %+v", n)
	}
	web := doc.Services["web"].Networks
	for _, k := range []string{"default", "backend", SharedNetworkKey} {
		if _, ok := web[k]; !ok {
			t.Errorf("web lost network %q: %v", k, web)
		}
	}
	if _, ok := doc.Services["db"]; ok {
		t.Error("db was not exposed but appears in the overlay")
	}
}

func TestOverlayRejects(t *testing.T) {
	normalized := []byte(`{"services":{"host":{"network_mode":"host"}}}`)
	for name, expose := range map[string]string{"unknown service": "nope", "network_mode": "host"} {
		_, err := Overlay(OverlayOptions{Ext: Extension{Expose: []string{expose}}, Network: "komposer"}, normalized)
		if err == nil || !strings.Contains(err.Error(), "x-komposer.expose") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestOverlayNothingExposed(t *testing.T) {
	out, err := Overlay(OverlayOptions{Network: "komposer"}, []byte(`{"services":{"web":{}}}`))
	if err != nil || out != nil {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestDecodeJSONRows(t *testing.T) {
	for name, in := range map[string]string{
		"array":  `[{"Name":"a"},{"Name":"b"}]`,
		"ndjson": "{\"Name\":\"a\"}\n{\"Name\":\"b\"}\n",
	} {
		rows, err := decodeJSONRows[ProjectStatus]([]byte(in))
		if err != nil || len(rows) != 2 || rows[1].Name != "b" {
			t.Errorf("%s: rows=%v err=%v", name, rows, err)
		}
	}
}

func configHashOf(t *testing.T, normalized string, key string) string {
	t.Helper()
	out, err := Overlay(OverlayOptions{HashKey: []byte(key)}, []byte(normalized))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]struct{ Labels map[string]string }
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Services["app"].Labels[ConfigHashLabel]
}

// Compose does not recreate a container when only a config's content
// changes; the label must change instead.
func TestConfigHashChangesWithInlineContent(t *testing.T) {
	tmpl := `{"services":{"app":{"configs":[{"source":"cfg"}]}},"configs":{"cfg":{"content":%q}}}`
	a := configHashOf(t, fmt.Sprintf(tmpl, "listen 8200"), "k")
	b := configHashOf(t, fmt.Sprintf(tmpl, "listen 8200\nlisten 8210"), "k")
	if a == "" || a == b {
		t.Fatalf("hash did not change with content: %q vs %q", a, b)
	}
	if again := configHashOf(t, fmt.Sprintf(tmpl, "listen 8200"), "k"); again != a {
		t.Fatal("hash is not stable for the same content")
	}
}

func TestConfigHashCoversFilesAndIsKeyed(t *testing.T) {
	f := filepath.Join(t.TempDir(), "db_password")
	os.WriteFile(f, []byte("hunter2"), 0o600)
	n := fmt.Sprintf(`{"services":{"app":{"secrets":[{"source":"pw"}]}},"secrets":{"pw":{"file":%q}}}`, f)
	a := configHashOf(t, n, "key-one")
	os.WriteFile(f, []byte("hunter3"), 0o600)
	if b := configHashOf(t, n, "key-one"); b == a {
		t.Fatal("hash did not change with the secret file")
	}
	// Keyed: a different install's key gives an unrelated label, so the label
	// is no oracle for guessing the secret.
	if c := configHashOf(t, n, "key-two"); c == configHashOf(t, n, "key-one") {
		t.Fatal("hash is not keyed")
	}
}

func TestNoConfigsNoLabel(t *testing.T) {
	if h := configHashOf(t, `{"services":{"app":{}}}`, "k"); h != "" {
		t.Fatalf("label on a service without configs: %q", h)
	}
}
