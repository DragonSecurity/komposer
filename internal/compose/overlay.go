package compose

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/DragonSecurity/komposer/internal/stackfs"
)

// SharedNetworkKey is the network key komposer adds to exposed services. It is
// namespaced so it cannot collide with a network the user declared.
const SharedNetworkKey = "komposer_shared"

// Extension is the `x-komposer` block a stack's compose file may declare:
//
//	x-komposer:
//	  expose: [web]   # services that join the shared network
//
// Only listed services are attached to the shared network. Everything else
// (databases, workers) stays on the stack's private default network, so one
// stack cannot reach another's internals just by being managed by komposer.
type Extension struct {
	Expose []string `yaml:"expose" json:"expose"`
	// Backup lists what to export from this stack's containers each night.
	Backup []Export `yaml:"backup" json:"backup"`
}

// ParseExtension reads the x-komposer block from raw compose YAML.
func ParseExtension(composeYAML []byte) (Extension, error) {
	var doc struct {
		X Extension `yaml:"x-komposer"`
	}
	if err := yaml.Unmarshal(composeYAML, &doc); err != nil {
		return Extension{}, fmt.Errorf("parse compose file: %w", err)
	}
	if err := checkExports(doc.X.Backup); err != nil {
		return Extension{}, err
	}
	return doc.X, nil
}

type serviceRef struct {
	Source string `json:"source"`
}

type normalizedProject struct {
	Services map[string]struct {
		NetworkMode string         `json:"network_mode"`
		Networks    map[string]any `json:"networks"`
		Configs     []serviceRef   `json:"configs"`
		Secrets     []serviceRef   `json:"secrets"`
		Volumes     []struct {
			Type     string `json:"type"`
			Source   string `json:"source"`
			Target   string `json:"target"`
			ReadOnly bool   `json:"read_only"`
		} `json:"volumes"`
	} `json:"services"`
	Configs map[string]struct {
		Content string `json:"content"`
		File    string `json:"file"`
	} `json:"configs"`
	Secrets map[string]struct {
		File string `json:"file"`
	} `json:"secrets"`
}

// ConfigHashLabel carries a keyed hash of the configs and secrets a service
// mounts. Compose does not recreate a container when only a config's inline
// content or a config/secret file's bytes change, so without it an edited
// config would sit unused while `up` reported success. A changed label forces
// the recreate.
const ConfigHashLabel = "dev.komposer.config-hash"

// OverlayOptions are what komposer adds to a stack at deploy time.
type OverlayOptions struct {
	Ext     Extension
	Network string
	// HashKey keys the config hash (HMAC-SHA256), so the label on a container
	// reveals nothing about a low-entropy secret behind it.
	HashKey []byte
	// Dir is the stack's folder. Read-only bind mounts from inside it count
	// as configuration and are hashed too.
	Dir string
}

// Overlay builds the override file komposer deploys a stack with:
//   - exposed services join the shared external network;
//   - services that mount configs, secrets or read-only stack files get ConfigHashLabel.
//
// normalized is the output of `docker compose config --format json` for the
// stack without the overlay. It is needed because compose replaces, rather
// than extends, a service's implicit `default` network once any network is
// listed: the overlay must repeat every network the service is already on.
//
// It returns nil when there is nothing to add.
func Overlay(opt OverlayOptions, normalized []byte) ([]byte, error) {
	var p normalizedProject
	if err := json.Unmarshal(normalized, &p); err != nil {
		return nil, fmt.Errorf("decode normalized compose config: %w", err)
	}
	services := map[string]map[string]any{}
	svc := func(name string) map[string]any {
		if services[name] == nil {
			services[name] = map[string]any{}
		}
		return services[name]
	}

	for _, name := range opt.Ext.Expose {
		s, ok := p.Services[name]
		if !ok {
			return nil, fmt.Errorf("x-komposer.expose: service %q is not defined in this stack", name)
		}
		if s.NetworkMode != "" {
			return nil, fmt.Errorf("x-komposer.expose: service %q uses network_mode %q and cannot join a network", name, s.NetworkMode)
		}
		nets := map[string]any{}
		for k := range s.Networks {
			nets[k] = map[string]any{}
		}
		nets[SharedNetworkKey] = map[string]any{}
		svc(name)["networks"] = nets
	}

	for _, e := range opt.Ext.Backup {
		if _, ok := p.Services[e.Service]; !ok {
			return nil, fmt.Errorf("x-komposer.backup: service %q is not defined in this stack", e.Service)
		}
	}

	names := make([]string, 0, len(p.Services))
	for name := range p.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		h, err := configHash(p, name, opt)
		if err != nil {
			return nil, err
		}
		if h != "" {
			svc(name)["labels"] = map[string]string{ConfigHashLabel: h}
		}
	}

	if len(services) == 0 {
		return nil, nil
	}
	doc := map[string]any{"services": services}
	if len(opt.Ext.Expose) > 0 {
		doc["networks"] = map[string]any{
			SharedNetworkKey: map[string]any{"external": true, "name": opt.Network},
		}
	}
	return yaml.Marshal(doc)
}

// configHash hashes everything a service mounts from configs and secrets, or
// returns "" if it mounts none. Secrets passed through the environment are
// not covered: compose does not put their values in the normalized config.
func configHash(p normalizedProject, service string, opt OverlayOptions) (string, error) {
	s := p.Services[service]
	hashed := len(s.Configs) > 0 || len(s.Secrets) > 0
	mac := hmac.New(sha256.New, opt.HashKey)
	write := func(kind, name string, data []byte) {
		// Length-prefixed fields, so no two inputs hash alike.
		fmt.Fprintf(mac, "%s:%d:%s:%d:", kind, len(name), name, len(data))
		mac.Write(data)
	}
	refs := func(rs []serviceRef) []string {
		out := make([]string, 0, len(rs))
		for _, r := range rs {
			out = append(out, r.Source)
		}
		sort.Strings(out)
		return out
	}
	for _, name := range refs(s.Configs) {
		c := p.Configs[name]
		switch {
		case c.File != "":
			b, err := os.ReadFile(c.File)
			if err != nil {
				return "", fmt.Errorf("config %q: %w", name, err)
			}
			write("config-file", name, b)
		default:
			write("config", name, []byte(c.Content))
		}
	}
	for _, name := range refs(s.Secrets) {
		if f := p.Secrets[name].File; f != "" {
			b, err := os.ReadFile(f)
			if err != nil {
				return "", fmt.Errorf("secret %q: %w", name, err)
			}
			write("secret-file", name, b)
		}
	}
	// Only read-only mounts: a writable one is the app's data, and hashing it
	// would recreate the container on every `up`.
	for _, v := range s.Volumes {
		if v.Type != "bind" || !v.ReadOnly || opt.Dir == "" {
			continue
		}
		rel, err := filepath.Rel(opt.Dir, v.Source)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			continue
		}
		if stackfs.Snapshot(opt.Dir, rel, func(name string, data []byte) { write("bind", name, data) }) {
			write("bind-target", v.Target, nil)
			hashed = true
		}
	}
	if !hashed {
		return "", nil
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}
