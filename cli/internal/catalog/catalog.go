// Package catalog resolves a module's tech to a profile: image, ordered phases, cache, env
// and containerize template. Catalogues are layered: the official one is embedded,
// user/organisation catalogues are added on top and replace whole entries with the same match.
package catalog

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"o3/internal/descriptor"
)

//go:embed official/*.yaml
var officialFS embed.FS

// File is the on-disk format of one catalogue file.
type File struct {
	Defaults []Default `yaml:"defaults"`
	Entries  []Entry   `yaml:"entries"`
}

// Default fills the fields a module omitted, when its given fields match.
type Default struct {
	Match descriptor.Tech `yaml:"match"`
	Fill  descriptor.Tech `yaml:"fill"`
}

// Entry is the full profile of one tech.
type Entry struct {
	Match        descriptor.Tech    `yaml:"match"`
	Image        string             `yaml:"image"`
	Protocols    []string           `yaml:"protocols"` // registry protocols the publish phase supports
	Phases       []descriptor.Phase `yaml:"phases"`
	Cache        Cache              `yaml:"cache"`
	Env          map[string]string  `yaml:"env"`
	Containerize *Containerize      `yaml:"containerize"`

	Source string `yaml:"-"` // catalogue the entry came from
}

type Cache struct {
	Paths []string `yaml:"paths"`
	Key   []string `yaml:"key"` // files hashed into the cache key, relative to the module
}

// Containerize is the default Dockerfile used by `containerize: {}` for this tech.
type Containerize struct {
	Produces   string   `yaml:"produces"`   // phase whose produces are consumed (usually build)
	Files      []string `yaml:"files"`      // files consumed from that phase
	Dockerfile string   `yaml:"dockerfile"` // template, uses the O3_* build args
}

// Catalog is the merged result of every layer.
type Catalog struct {
	defaults []Default
	entries  map[string]Entry // by match key
	Sources  []string         // layers, in order, with their fingerprints
}

func key(t descriptor.Tech) string {
	return strings.Join([]string{t.Lang, t.Tool, t.Runtime, t.Version}, "|")
}

// TechString renders a tech for messages: java/maven@21, ts/pnpm/node@22.
func TechString(t descriptor.Tech) string {
	parts := []string{t.Lang}
	for _, p := range []string{t.Tool, t.Runtime} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	s := strings.Join(parts, "/")
	if t.Version != "" {
		s += "@" + t.Version
	}
	return s
}

// Official returns the embedded catalogue.
func Official() (*Catalog, error) {
	c := &Catalog{entries: map[string]Entry{}}
	files, err := fs.Glob(officialFS, "official/*.yaml")
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	for _, f := range files {
		data, err := officialFS.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if err := c.addLayer(data, "official:"+f); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// AddFile adds a user/organisation catalogue layer on top.
func (c *Catalog) AddFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return c.addLayer(data, path)
}

func (c *Catalog) addLayer(data []byte, source string) error {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return fmt.Errorf("catalogue %s: %w", source, err)
	}
	for i, e := range f.Entries {
		if e.Match.Lang == "" {
			return fmt.Errorf("catalogue %s: entries[%d]: match.lang is required", source, i)
		}
		if e.Image == "" {
			return fmt.Errorf("catalogue %s: entries[%d] (%s): image is required", source, i, TechString(e.Match))
		}
		seen := map[string]bool{}
		for _, p := range e.Phases {
			if p.Name == "" || seen[p.Name] {
				return fmt.Errorf("catalogue %s: %s: empty or duplicate phase %q", source, TechString(e.Match), p.Name)
			}
			seen[p.Name] = true
		}
		e.Source = source
		c.entries[key(e.Match)] = e // whole-entry replacement, never field merge
	}
	// Later layers' defaults take precedence.
	c.defaults = append(append([]Default{}, f.Defaults...), c.defaults...)
	c.Sources = append(c.Sources, source+"@"+fingerprint(data))
	return nil
}

// Resolve applies defaults then matches exactly, field by field.
func (c *Catalog) Resolve(t descriptor.Tech) (Entry, descriptor.Tech, error) {
	full := c.fill(t)
	if e, ok := c.entries[key(full)]; ok {
		return clone(e), full, nil
	}
	var candidates []string
	for _, e := range c.entries {
		if e.Match.Lang == full.Lang {
			candidates = append(candidates, TechString(e.Match))
		}
	}
	sort.Strings(candidates)
	hint := ""
	if len(candidates) > 0 {
		hint = " (available for " + full.Lang + ": " + strings.Join(candidates, ", ") + ")"
	}
	return Entry{}, full, fmt.Errorf("no catalogue entry for tech %s%s", TechString(full), hint)
}

func (c *Catalog) fill(t descriptor.Tech) descriptor.Tech {
	for _, d := range c.defaults {
		if !matchesGiven(d.Match, t) {
			continue
		}
		if t.Tool == "" {
			t.Tool = d.Fill.Tool
		}
		if t.Runtime == "" {
			t.Runtime = d.Fill.Runtime
		}
		if t.Version == "" {
			t.Version = d.Fill.Version
		}
		break
	}
	return t
}

// matchesGiven: every non-empty field of the default's match equals the module's field.
func matchesGiven(m, t descriptor.Tech) bool {
	eq := func(a, b string) bool { return a == "" || a == b }
	return eq(m.Lang, t.Lang) && eq(m.Tool, t.Tool) && eq(m.Runtime, t.Runtime) && eq(m.Version, t.Version)
}

// Generic is the profile of a module that forces an image without a catalogued tech:
// standard phases, executed through the o3-base dispatcher of that image.
func Generic(image string) Entry {
	return Entry{
		Image: image,
		Phases: []descriptor.Phase{
			{Name: "version", Outputs: []string{"version"}},
			{Name: "build"},
			{Name: "test"},
			{Name: "publish", Outputs: []string{"artifact"}},
		},
		Source: "generic",
	}
}

func fingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])[:12]
}

func clone(e Entry) Entry {
	e.Phases = append([]descriptor.Phase(nil), e.Phases...)
	env := make(map[string]string, len(e.Env))
	for k, v := range e.Env {
		env[k] = v
	}
	e.Env = env
	return e
}
