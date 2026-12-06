package descriptor

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"o3/internal/placeholder"
)

var (
	nameRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	dockerTagRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	knownTarget = map[string]bool{"github": true, "gitlab": true}
	secretTypes = map[string]bool{"native": true, "vault": true, "aws-secrets-manager": true, "gcp-secret-manager": true, "azure-key-vault": true}
	regTypes    = map[string]bool{"docker": true, "npm": true, "maven": true, "pypi": true, "generic": true}
	modes       = map[string]bool{"suffix": true, "strict": true}
)

type collector struct {
	d  *Descriptor
	ds Diagnostics
}

func (c *collector) add(p, format string, args ...any) {
	c.ds = append(c.ds, Diagnostic{File: c.d.File, Line: c.d.LineOf(p), Path: p, Message: fmt.Sprintf(format, args...)})
}

// Validate checks everything that can be checked without a catalogue.
// Catalogue-dependent rules (tech resolution, outputs, phases) live in the planner.
func Validate(d *Descriptor) Diagnostics {
	c := &collector{d: d}
	c.project()
	c.targets()
	c.environments()
	c.branches()
	c.secretSources()
	c.registries()
	c.policies()
	c.envBlock()
	c.modules()
	sort.SliceStable(c.ds, func(i, j int) bool { return c.ds[i].Line < c.ds[j].Line })
	return c.ds
}

func (c *collector) project() {
	if c.d.Project.Name == "" {
		c.add("project.name", "is required")
	} else if !nameRe.MatchString(c.d.Project.Name) {
		c.add("project.name", "must match %s", nameRe)
	}
	for i, w := range c.d.Project.Watch {
		c.relPath(fmt.Sprintf("project.watch[%d]", i), w)
	}
}

func (c *collector) targets() {
	if len(c.d.Targets) == 0 {
		c.add("targets", "at least one target is required (github, gitlab)")
	}
	seen := map[string]bool{}
	for i, t := range c.d.Targets {
		p := fmt.Sprintf("targets[%d]", i)
		if !knownTarget[t] {
			c.add(p, "unknown target %q (supported: github, gitlab)", t)
		}
		if seen[t] {
			c.add(p, "duplicate target %q", t)
		}
		seen[t] = true
	}
}

func (c *collector) envNames() map[string]bool {
	m := map[string]bool{}
	for _, e := range c.d.Environments {
		m[e.Name] = true
	}
	return m
}

func (c *collector) environments() {
	seen := map[string]bool{}
	for i, e := range c.d.Environments {
		p := fmt.Sprintf("environments[%d]", i)
		if !nameRe.MatchString(e.Name) {
			c.add(p+".name", "must match %s", nameRe)
		}
		if seen[e.Name] {
			c.add(p+".name", "duplicate environment %q", e.Name)
		}
		seen[e.Name] = true
	}
}

func (c *collector) branches() {
	envs := c.envNames()
	for name, b := range c.d.Branches {
		p := "branches." + name
		if !modes[b.Versioning] {
			c.add(p+".versioning", "must be suffix or strict, got %q", b.Versioning)
		}
		for i, e := range b.Deploy {
			if !envs[e] {
				c.add(fmt.Sprintf("%s.deploy[%d]", p, i), "unknown environment %q", e)
			}
		}
	}
}

func (c *collector) secretSources() {
	for id, s := range c.d.SecretSources {
		p := "secretSources." + id
		if !nameRe.MatchString(id) {
			c.add(p, "source id must match %s", nameRe)
		}
		if !secretTypes[s.Type] {
			c.add(p+".type", "unknown secret source type %q", s.Type)
		}
		for k, v := range s.Params {
			c.noSecretRefs(p+"."+k, v)
		}
	}
}

func (c *collector) registries() {
	for id, r := range c.d.Registries {
		p := "registries." + id
		if !nameRe.MatchString(id) {
			c.add(p, "registry id must match %s", nameRe)
		}
		if !regTypes[r.Type] {
			c.add(p+".type", "unknown registry protocol %q (docker, npm, maven, pypi, generic)", r.Type)
		}
		if r.URL == "" {
			c.add(p+".url", "is required")
		}
		for k, v := range r.Auth {
			c.refs(p+".auth."+k, v, "")
		}
	}
}

func (c *collector) policies() {
	envs := c.envNames()
	for i, e := range c.d.Policies.ProtectedEnvironments {
		if !envs[e] {
			c.add(fmt.Sprintf("policies.protectedEnvironments[%d]", i), "unknown environment %q", e)
		}
	}
}

func (c *collector) envBlock() {
	envs := c.envNames()
	for k, v := range c.d.Env.Project {
		c.refs("env.project."+k, v, "")
	}
	for e, vars := range c.d.Env.Environments {
		if !envs[e] {
			c.add("env.environments."+e, "unknown environment %q", e)
		}
		for k, v := range vars {
			c.refs("env.environments."+e+"."+k, v, "")
		}
	}
}

func (c *collector) modules() {
	if len(c.d.Modules) == 0 {
		c.add("modules", "at least one module is required")
	}
	for _, name := range c.d.ModuleNames() {
		m := c.d.Modules[name]
		p := "modules." + name
		if !nameRe.MatchString(name) {
			c.add(p, "module name must match %s", nameRe)
		}
		if placeholder.Reserved[name] {
			c.add(p, "%q is a reserved name", name)
		}
		if m.Path == "" {
			c.add(p+".path", "is required: it tells o3 where the module lives")
		} else {
			c.relPath(p+".path", m.Path)
		}
		if m.Tech.Lang == "" && m.Image == "" {
			c.add(p+".tech", "tech.lang is required (or force an image)")
		}
		for i, w := range m.Watch {
			c.relPath(fmt.Sprintf("%s.watch[%d]", p, i), w)
		}
		for i, dep := range m.DependsOn {
			c.moduleRef(fmt.Sprintf("%s.dependsOn[%d]", p, i), name, dep)
		}
		if m.Version.From != "" {
			c.moduleRef(p+".version.from", name, m.Version.From)
		}
		if m.Version.Mode != "" && !modes[m.Version.Mode] {
			c.add(p+".version.mode", "must be suffix or strict, got %q", m.Version.Mode)
		}
		for k, v := range m.Env {
			c.refs(p+".env."+k, v, name)
		}
		for i, ph := range m.Add {
			pp := fmt.Sprintf("%s.add[%d]", p, i)
			c.phase(pp, ph, name)
			if ph.After == "" {
				c.add(pp+".after", "is required for an added phase")
			}
		}
		for i, ph := range m.Override {
			pp := fmt.Sprintf("%s.override[%d]", p, i)
			c.phase(pp, ph, name)
			if ph.After != "" {
				c.add(pp+".after", "only allowed in add: an override keeps the inherited position")
			}
		}
		for i, s := range m.Skip {
			if s == "" {
				c.add(fmt.Sprintf("%s.skip[%d]", p, i), "empty phase name")
			}
		}
		for i, cs := range m.Consumes {
			pp := fmt.Sprintf("%s.consumes[%d]", p, i)
			c.moduleRef(pp+".from", name, cs.From)
			if cs.Phase == "" {
				c.add(pp+".phase", "is required")
			}
			if len(cs.Files) == 0 {
				c.add(pp+".files", "at least one file pattern is required")
			}
		}
		c.registryRefs(p+".publish.to", m.Publish.To)
		c.registryRefs(p+".pull.from", m.Pull.From)
		if m.Containerize != nil {
			if m.Containerize.Dockerfile != "" {
				c.relPath(p+".containerize.dockerfile", m.Containerize.Dockerfile)
			}
			c.registryRefs(p+".containerize.publish.to", m.Containerize.Publish.To)
		}
		if m.Bootstrap != nil {
			if len(m.Bootstrap.Tags) == 0 {
				c.add(p+".bootstrap.tags", "at least one tag is required: the tags your jobs pull")
			}
			for i, t := range m.Bootstrap.Tags {
				if !dockerTagRe.MatchString(t) {
					c.add(fmt.Sprintf("%s.bootstrap.tags[%d]", p, i), "%q is not a valid docker tag", t)
				}
			}
		}
	}
}

func (c *collector) phase(p string, ph Phase, module string) {
	if !nameRe.MatchString(ph.Name) {
		c.add(p+".name", "phase name must match %s", nameRe)
	}
	for i, s := range ph.Steps {
		if s.Run == "" {
			c.add(fmt.Sprintf("%s.steps[%d].run", p, i), "is required")
		}
		c.refs(fmt.Sprintf("%s.steps[%d].run", p, i), s.Run, module)
	}
}

func (c *collector) moduleRef(p, self, target string) {
	if target == self {
		c.add(p, "a module cannot reference itself")
		return
	}
	if _, ok := c.d.Modules[target]; !ok {
		c.add(p, "unknown module %q%s", target, suggest(target, keys(c.d.Modules)))
	}
}

func (c *collector) registryRefs(p string, ids []string) {
	for i, id := range ids {
		if _, ok := c.d.Registries[id]; !ok {
			c.add(p+"["+strconv.Itoa(i)+"]", "unknown registry %q%s", id, suggest(id, keys(c.d.Registries)))
		}
	}
}

// refs validates the ${...} references of a value. module is the owning module ("" at project level).
func (c *collector) refs(p, value, module string) {
	refs, err := placeholder.Refs(value)
	if err != nil {
		c.add(p, "%v", err)
		return
	}
	for _, r := range refs {
		switch r.Kind {
		case placeholder.KindSecret:
			if _, ok := c.d.SecretSources[r.Source]; !ok {
				c.add(p, "unknown secret source %q in ${%s}%s", r.Source, r.Raw, suggest(r.Source, keys(c.d.SecretSources)))
			}
		case placeholder.KindOutput:
			if module == "" {
				c.add(p, "module outputs (${%s}) can only be used inside a module", r.Raw)
			} else if r.Module == module {
				c.add(p, "a module cannot reference its own output ${%s}", r.Raw)
			} else if _, ok := c.d.Modules[r.Module]; !ok {
				c.add(p, "unknown module %q in ${%s}%s", r.Module, r.Raw, suggest(r.Module, keys(c.d.Modules)))
			}
		case placeholder.KindContext:
			if r.Scope == "module" && module == "" {
				c.add(p, "${module.name} can only be used inside a module")
			}
		}
	}
}

func (c *collector) noSecretRefs(p, value string) {
	refs, err := placeholder.Refs(value)
	if err != nil {
		c.add(p, "%v", err)
		return
	}
	if len(refs) > 0 {
		c.add(p, "references are not allowed in a secret source definition")
	}
}

func (c *collector) relPath(p, v string) {
	clean := path.Clean(strings.ReplaceAll(v, "\\", "/"))
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		c.add(p, "must be a path relative to the repository root, inside it: %q", v)
	}
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// suggest returns ` (did you mean "x"?)` for the closest candidate, if close enough.
func suggest(got string, candidates []string) string {
	best, bestD := "", 3
	for _, c := range candidates {
		if d := levenshtein(got, c); d < bestD {
			best, bestD = c, d
		}
	}
	if best == "" {
		return ""
	}
	return fmt.Sprintf(" (did you mean %q?)", best)
}

func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// Suggest is exported for other packages (catalogue resolution).
func Suggest(got string, candidates []string) string { return suggest(got, candidates) }
