// Package config layers the configuration o3 generates from:
//
//	official catalogue  <  global (~/.o3/config.yaml)  <  local (--config / O3_CONFIG)  <  o3.yaml
//
// Everything that changes the generated files is fingerprinted, so the header of the
// generated CI shows which configuration produced it.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"

	"o3/internal/catalog"
	"o3/internal/descriptor"
	"o3/internal/limits"
)

// File is a global or local configuration file.
type File struct {
	Catalogs      []string                           `yaml:"catalogs"` // relative to the config file
	SecretSources map[string]descriptor.SecretSource `yaml:"secretSources"`
	Registries    map[string]descriptor.Registry     `yaml:"registries"`
	Policies      descriptor.Policies                `yaml:"policies"`
	Targets       map[string]TargetConfig            `yaml:"targets"`
}

type TargetConfig struct {
	Limits    string           `yaml:"limits"`
	Overrides limits.Overrides `yaml:"overrides"`
}

// Options select the layers. Empty Global means ~/.o3/config.yaml if it exists.
type Options struct {
	Descriptor string
	Global     string
	Local      string   // --config, else $O3_CONFIG
	Targets    []string // --target: restricts o3.yaml targets
	NoGlobal   bool     // tests: ignore the user's global config
}

// Resolved is the merged input of the planner.
type Resolved struct {
	Descriptor *descriptor.Descriptor
	Catalog    *catalog.Catalog
	Limits     map[string]limits.Profile // by target
	Sources    []string                  // every layer with its fingerprint, in order
}

// Load merges every layer, then validates the descriptor.
func Load(o Options) (*Resolved, error) {
	d, err := descriptor.Read(o.Descriptor)
	if err != nil {
		return nil, err
	}
	cat, err := catalog.Official()
	if err != nil {
		return nil, err
	}
	r := &Resolved{Descriptor: d, Catalog: cat, Limits: map[string]limits.Profile{}}

	var layers []string
	if !o.NoGlobal {
		g := o.Global
		if g == "" {
			if home, err := os.UserHomeDir(); err == nil {
				if p := filepath.Join(home, ".o3", "config.yaml"); exists(p) {
					g = p
				}
			}
		}
		if g != "" {
			layers = append(layers, g)
		}
	}
	local := o.Local
	if local == "" {
		local = os.Getenv("O3_CONFIG")
	}
	if local != "" {
		layers = append(layers, local)
	}

	merged := File{SecretSources: map[string]descriptor.SecretSource{}, Registries: map[string]descriptor.Registry{}, Targets: map[string]TargetConfig{}}
	for _, path := range layers {
		f, fp, err := readFile(path)
		if err != nil {
			return nil, err
		}
		r.Sources = append(r.Sources, "config:"+path+"@"+fp)
		for _, c := range f.Catalogs {
			if err := cat.AddFile(relTo(path, c)); err != nil {
				return nil, err
			}
		}
		for k, v := range f.SecretSources {
			merged.SecretSources[k] = v
		}
		for k, v := range f.Registries {
			merged.Registries[k] = v
		}
		merged.Policies = harden(merged.Policies, f.Policies)
		for k, v := range f.Targets {
			merged.Targets[k] = v
		}
	}
	for _, c := range d.Catalogs {
		if err := cat.AddFile(relTo(o.Descriptor, c)); err != nil {
			return nil, err
		}
	}
	r.Sources = append(cat.Sources, r.Sources...)
	if data, err := os.ReadFile(o.Descriptor); err == nil {
		r.Sources = append(r.Sources, "descriptor:"+filepath.Base(o.Descriptor)+"@"+fingerprint(data))
	}

	// o3.yaml wins on ids it defines itself; policies can only be hardened by the repo.
	d.SecretSources = mergeMap(merged.SecretSources, d.SecretSources)
	d.Registries = mergeMap(merged.Registries, d.Registries)
	d.Policies = harden(merged.Policies, d.Policies)

	if len(o.Targets) > 0 {
		d.Targets = o.Targets
	}
	if ds := descriptor.Validate(d); len(ds) > 0 {
		return nil, ds
	}
	for _, t := range d.Targets {
		tc := merged.Targets[t]
		p, err := limits.For(t, tc.Limits, tc.Overrides)
		if err != nil {
			return nil, fmt.Errorf("targets.%s: %w", t, err)
		}
		r.Limits[t] = p
	}
	return r, nil
}

// harden combines an imposed policy with a stricter-or-equal one: required phases and
// protected environments accumulate; allowed registries can only shrink.
func harden(base, next descriptor.Policies) descriptor.Policies {
	out := descriptor.Policies{
		RequiredPhases:        union(base.RequiredPhases, next.RequiredPhases),
		ProtectedEnvironments: union(base.ProtectedEnvironments, next.ProtectedEnvironments),
	}
	switch {
	case len(base.AllowedRegistries) == 0:
		out.AllowedRegistries = next.AllowedRegistries
	case len(next.AllowedRegistries) == 0:
		out.AllowedRegistries = base.AllowedRegistries
	default:
		for _, r := range next.AllowedRegistries {
			if slices.Contains(base.AllowedRegistries, r) {
				out.AllowedRegistries = append(out.AllowedRegistries, r)
			}
		}
		if len(out.AllowedRegistries) == 0 {
			out.AllowedRegistries = []string{"<none: the repository and organisation allow-lists do not intersect>"}
		}
	}
	return out
}

func union(a, b []string) []string {
	out := append([]string{}, a...)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func mergeMap[V any](base, over map[string]V) map[string]V {
	out := map[string]V{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

func readFile(path string) (File, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return File{}, "", err
	}
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return File{}, "", fmt.Errorf("config %s: %w", path, err)
	}
	return f, fingerprint(data), nil
}

func relTo(base, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(filepath.Dir(base), p)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func fingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])[:12]
}
