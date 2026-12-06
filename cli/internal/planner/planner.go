// Package planner turns a validated descriptor and a catalogue into the neutral model:
// profiles, phases, virtual container modules, dependency graph, affected-path closure,
// placeholder checks and policies. It does no I/O.
package planner

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"o3/internal/catalog"
	"o3/internal/descriptor"
	"o3/internal/model"
	"o3/internal/placeholder"
)

// Error lists every planning problem at once.
type Error []string

func (e Error) Error() string { return strings.Join(e, "\n") }

type planner struct {
	d    *descriptor.Descriptor
	cat  *catalog.Catalog
	errs Error
	mods map[string]*model.Module
	// containerize templates keyed by virtual module
	entries map[string]catalog.Entry
}

func (p *planner) fail(format string, args ...any) {
	p.errs = append(p.errs, fmt.Sprintf(format, args...))
}

// Build produces the plan, or every problem found.
func Build(d *descriptor.Descriptor, cat *catalog.Catalog, sources []string) (*model.Plan, error) {
	p := &planner{d: d, cat: cat, mods: map[string]*model.Module{}, entries: map[string]catalog.Entry{}}
	plan := &model.Plan{
		Project:      d.Project.Name,
		MainBranch:   d.Project.MainBranch,
		ProjectWatch: d.Project.Watch,
		Sources:      sources,
	}
	plan.Branches = p.branches()
	plan.Environments = p.environments()
	plan.ProjectEnv = p.envVars("env.project", d.Env.Project)
	plan.SecretSources = map[string]model.SecretSource{}
	for id, s := range d.SecretSources {
		plan.SecretSources[id] = model.SecretSource{Type: s.Type, Params: s.Params}
	}

	for _, name := range d.ModuleNames() {
		p.module(name, d.Modules[name])
	}
	for _, name := range d.ModuleNames() {
		if c := d.Modules[name].Containerize; c != nil {
			p.containerize(name, d.Modules[name], c)
		}
	}
	if len(p.errs) > 0 {
		return nil, p.errs
	}
	p.links()
	p.policies()
	p.bootstrap(plan.ProjectEnv)
	if len(p.errs) > 0 {
		return nil, p.errs
	}
	order, err := p.topo()
	if err != nil {
		return nil, err
	}
	for _, n := range order {
		plan.Modules = append(plan.Modules, p.mods[n])
	}
	p.watched(plan)
	plan.Secrets = p.secrets(plan)
	return plan, nil
}

func (p *planner) branches() []model.Branch {
	var out []model.Branch
	for name, b := range p.d.Branches {
		out = append(out, model.Branch{Pattern: name, Versioning: b.Versioning, Deploy: b.Deploy, Main: name == p.d.Project.MainBranch})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Main != out[j].Main {
			return out[i].Main
		}
		return out[i].Pattern < out[j].Pattern
	})
	return out
}

func (p *planner) environments() []model.Environment {
	var out []model.Environment
	for _, e := range p.d.Environments {
		env := model.Environment{Name: e.Name, Approval: e.Approval || slices.Contains(p.d.Policies.ProtectedEnvironments, e.Name)}
		env.Env = p.envVars("env.environments."+e.Name, p.d.Env.Environments[e.Name])
		out = append(out, env)
	}
	return out
}

func (p *planner) envVars(where string, vars map[string]string) []model.EnvVar {
	names := make([]string, 0, len(vars))
	for k := range vars {
		names = append(names, k)
	}
	sort.Strings(names)
	var out []model.EnvVar
	for _, k := range names {
		v, err := model.NewValue(vars[k])
		if err != nil {
			p.fail("%s.%s: %v", where, k, err)
			continue
		}
		out = append(out, model.EnvVar{Name: k, Value: v})
	}
	return out
}

func (p *planner) module(name string, m descriptor.Module) {
	where := "modules." + name
	var entry catalog.Entry
	tech := "image:" + m.Image
	if m.Tech.Lang != "" {
		e, full, err := p.cat.Resolve(m.Tech)
		switch {
		case err == nil:
			entry, tech = e, catalog.TechString(full)
		case m.Image != "":
			entry = catalog.Generic(m.Image) // unknown tech, forced image: standard phases
			tech = catalog.TechString(full)
		default:
			p.fail("%s.tech: %v", where, err)
			return
		}
	} else {
		entry = catalog.Generic(m.Image)
	}
	if m.Image != "" {
		entry.Image = m.Image
	}

	mod := &model.Module{
		Name:    name,
		Path:    clean(m.Path),
		Tech:    tech,
		Image:   entry.Image,
		Source:  entry.Source,
		Watch:   cleanAll(m.Watch),
		Version: model.VersionRule{From: m.Version.From, Mode: m.Version.Mode},
		Outputs: map[string]string{},
	}
	if entry.Match.Lang == "docker" {
		mod.Dockerfile = path.Join(mod.Path, "Dockerfile")
	}
	mod.BaseEnv = p.envVars("catalogue "+entry.Source, entry.Env)
	mod.Env = p.envVars(where+".env", m.Env)
	mod.Cache = model.Cache{Paths: entry.Cache.Paths, Key: prefixAll(mod.Path, entry.Cache.Key)}
	mod.Phases = p.phases(where, mod, entry.Phases, m)
	for _, ph := range mod.Phases {
		if ph.Name == "version" {
			for _, o := range ph.Outputs {
				mod.Outputs[o] = name
			}
		}
	}
	mod.Publish = p.registryUses(where+".publish.to", m.Publish.To, entry, true)
	if len(mod.Publish) == 0 {
		// Nowhere to publish: the phase would have nothing to do.
		mod.Phases = slices.DeleteFunc(mod.Phases, func(ph *model.Phase) bool { return ph.Name == "publish" })
	}
	mod.Pull = p.registryUses(where+".pull.from", m.Pull.From, entry, false)
	for _, c := range m.Consumes {
		mod.Consumes = append(mod.Consumes, model.Consume{From: c.From, Phase: c.Phase, Files: c.Files})
	}
	if m.Bootstrap != nil {
		mod.Bootstrap = m.Bootstrap.Tags
	}
	p.mods[name] = mod
	p.entries[name] = entry
}

// phases applies skip, override and add to the inherited lifecycle.
func (p *planner) phases(where string, mod *model.Module, inherited []descriptor.Phase, m descriptor.Module) []*model.Phase {
	list := append([]descriptor.Phase(nil), inherited...)
	has := func(n string) int {
		return slices.IndexFunc(list, func(ph descriptor.Phase) bool { return ph.Name == n })
	}
	for _, s := range m.Skip {
		i := has(s)
		if i < 0 {
			p.fail("%s.skip: phase %q is not in the %s lifecycle%s", where, s, mod.Tech, descriptor.Suggest(s, names(list)))
			continue
		}
		if s == "version" {
			p.fail("%s.skip: the version phase cannot be skipped: it carries the module's exact version", where)
			continue
		}
		if slices.Contains(p.d.Policies.RequiredPhases, s) {
			p.fail("%s.skip: policy requiredPhases forbids skipping %q", where, s)
			continue
		}
		list = slices.Delete(list, i, i+1)
	}
	for _, o := range m.Override {
		i := has(o.Name)
		if i < 0 {
			p.fail("%s.override: phase %q is not in the %s lifecycle (use add to create one)%s", where, o.Name, mod.Tech, descriptor.Suggest(o.Name, names(list)))
			continue
		}
		list[i] = o
	}
	for _, a := range m.Add {
		if has(a.Name) >= 0 {
			p.fail("%s.add: phase %q already exists (use override to redefine it)", where, a.Name)
			continue
		}
		i := has(a.After)
		if i < 0 {
			p.fail("%s.add: after %q: no such phase%s", where, a.After, descriptor.Suggest(a.After, names(list)))
			continue
		}
		a.After = ""
		list = slices.Insert(list, i+1, a)
	}
	if has("version") < 0 {
		p.fail("%s: the %s lifecycle has no version phase", where, mod.Tech)
	}

	var out []*model.Phase
	for _, ph := range list {
		mp := &model.Phase{
			Name:           ph.Name,
			Image:          ph.Image,
			Produces:       prefixAll(mod.Path, ph.Produces),
			Outputs:        ph.Outputs,
			PerEnvironment: ph.PerEnvironment,
			Always:         ph.Name == "version",
		}
		if mp.Image == "" {
			mp.Image = mod.Image
		}
		if mp.Always && mp.PerEnvironment {
			p.fail("%s: the version phase cannot be perEnvironment", where)
		}
		steps := ph.Steps
		if len(steps) == 0 {
			steps = []descriptor.Step{{Run: "o3 " + ph.Name}}
		}
		for _, s := range steps {
			v, err := model.NewValue(s.Run)
			if err != nil {
				p.fail("%s: phase %s: %v", where, ph.Name, err)
				continue
			}
			mp.Steps = append(mp.Steps, model.Step{Name: s.Name, Run: v})
		}
		out = append(out, mp)
	}
	return out
}

func (p *planner) registryUses(where string, ids []string, entry catalog.Entry, publish bool) []model.RegistryUse {
	var out []model.RegistryUse
	for _, id := range ids {
		r := p.d.Registries[id]
		if publish && len(entry.Protocols) > 0 && !slices.Contains(entry.Protocols, r.Type) {
			p.fail("%s: registry %q speaks %s, but the %s image publishes only %v", where, id, r.Type, catalog.TechString(entry.Match), entry.Protocols)
		}
		out = append(out, model.RegistryUse{ID: id, Type: r.Type, URL: r.URL, Auth: p.envVars("registries."+id+".auth", r.Auth)})
	}
	return out
}

// containerize adds the virtual docker module that packages a module's build output.
func (p *planner) containerize(parentName string, parent descriptor.Module, c *descriptor.Containerize) {
	name := parentName + "-container"
	where := "modules." + parentName + ".containerize"
	if _, exists := p.d.Modules[name]; exists {
		p.fail("%s: module %q already exists, rename it or declare the image module explicitly", where, name)
		return
	}
	pe, ok := p.entries[parentName]
	if !ok {
		return // parent already failed
	}
	pm := p.mods[parentName]
	dockerTech := descriptor.Tech{Lang: "docker"}
	vm := descriptor.Module{
		Path:    parent.Path,
		Tech:    dockerTech,
		Version: descriptor.VersionSpec{From: parentName},
		Publish: c.Publish,
	}
	var files []string
	producer := "build"
	if pe.Containerize != nil {
		producer = pe.Containerize.Produces
		files = pe.Containerize.Files
	}
	if c.Dockerfile == "" && (pe.Containerize == nil || pe.Containerize.Dockerfile == "") {
		p.fail("%s: no Dockerfile template for %s in the catalogue: set containerize.dockerfile", where, pm.Tech)
		return
	}
	if len(files) == 0 {
		if ph := pm.Phase(producer); ph != nil {
			files = trimPrefixAll(pm.Path, ph.Produces)
		}
	}
	vm.Consumes = []descriptor.Consume{{From: parentName, Phase: producer, Files: files}}
	p.d.Modules[name] = vm // visible to the link checks below, never written back to o3.yaml
	p.module(name, vm)
	v := p.mods[name]
	if v == nil {
		return
	}
	v.Virtual, v.Parent = true, parentName
	if c.Dockerfile != "" {
		v.Dockerfile = clean(c.Dockerfile)
	} else {
		v.Dockerfile = path.Join(".o3", "docker", parentName, "Dockerfile")
		v.GeneratedFiles = map[string]string{v.Dockerfile: pe.Containerize.Dockerfile}
	}
	// Promote outputs the parent does not have (image) so users write ${api.image}.
	for o := range v.Outputs {
		if _, has := pm.Outputs[o]; !has {
			pm.Outputs[o] = name
		}
	}
}

// links resolves dependencies: dependsOn, output references, consumes and version.from.
func (p *planner) links() {
	for _, name := range sortedKeys(p.mods) {
		mod := p.mods[name]
		deps := map[string]bool{}
		for _, dep := range p.d.Modules[name].DependsOn {
			deps[dep] = true
		}
		if f := mod.Version.From; f != "" {
			deps[f] = true
		}
		check := func(where string, v model.Value) {
			for _, r := range v.Refs() {
				if r.Kind != placeholder.KindOutput {
					continue
				}
				target := p.mods[r.Module]
				if target == nil {
					p.fail("%s: unknown module %q in ${%s}", where, r.Module, r.Raw)
					continue
				}
				owner, ok := target.Outputs[r.Output]
				if !ok {
					p.fail("%s: module %q has no output %q in ${%s} (available: %s)", where, r.Module, r.Output, r.Raw, strings.Join(sortedKeys(target.Outputs), ", "))
					continue
				}
				deps[owner] = true
				if owner != r.Module {
					deps[r.Module] = true
				}
			}
		}
		for _, e := range mod.Env {
			check("modules."+name+".env."+e.Name, e.Value)
		}
		for _, ph := range mod.Phases {
			for _, s := range ph.Steps {
				check("modules."+name+" phase "+ph.Name, s.Run)
			}
		}
		for i := range mod.Consumes {
			c := &mod.Consumes[i]
			src := p.mods[c.From]
			if src == nil {
				continue
			}
			deps[c.From] = true
			ph := src.Phase(c.Phase)
			if ph == nil {
				p.fail("modules.%s.consumes: module %q has no phase %q", name, c.From, c.Phase)
				continue
			}
			for _, f := range c.Files {
				full := path.Join(src.Path, f)
				if !matchesAny(full, ph.Produces) {
					p.fail("modules.%s.consumes: %q is not declared in the produces of %s/%s (%v)", name, f, c.From, c.Phase, trimPrefixAll(src.Path, ph.Produces))
				}
			}
			c.Registry = len(src.Publish) > 0
		}
		delete(deps, name)
		mod.Deps = sortedKeys(deps)
	}
}

func (p *planner) policies() {
	allowed := p.d.Policies.AllowedRegistries
	if len(allowed) == 0 {
		return
	}
	for _, name := range sortedKeys(p.mods) {
		mod := p.mods[name]
		for _, ph := range mod.Phases {
			if !imageAllowed(ph.Image, allowed) {
				p.fail("modules.%s phase %s: image %q is not in policies.allowedRegistries %v", name, ph.Name, ph.Image, allowed)
			}
		}
	}
}

// bootstrap checks the modules of the bootstrap run. That run builds images with docker alone,
// outside the pipeline: no version job runs, so the only value another module can give is the
// image another bootstrapped module has just pushed (${base.image} = <registry>/<name>:<tag>).
func (p *planner) bootstrap(projectEnv []model.EnvVar) {
	for _, name := range sortedKeys(p.mods) {
		m := p.mods[name]
		if len(m.Bootstrap) == 0 {
			continue
		}
		where := "modules." + name + ".bootstrap"
		if m.Dockerfile == "" {
			p.fail("%s: only docker modules (tech.lang: docker) can be bootstrapped, %s is %s", where, name, m.Tech)
			continue
		}
		docker := false
		for _, r := range m.Publish {
			docker = docker || r.Type == "docker"
		}
		if !docker {
			p.fail("%s: the module must publish to a docker registry (publish.to), the bootstrap run pushes there", where)
		}
		for _, layer := range [][]model.EnvVar{m.BaseEnv, projectEnv, m.Env} {
			for _, e := range layer {
				if e.Name == "O3_IMAGE_NAME" && !e.Value.Literal() {
					p.fail("%s: O3_IMAGE_NAME must be a plain value, the bootstrap run names the image before any job ran", where)
				}
				for _, r := range e.Value.Refs() {
					if r.Kind != placeholder.KindOutput {
						continue
					}
					owner := p.mods[p.mods[r.Module].Outputs[r.Output]]
					if r.Output != "image" || owner == nil || len(owner.Bootstrap) == 0 {
						p.fail("%s: env %s uses ${%s.%s}, which has no value in the bootstrap run: only the image of another bootstrapped module can be used", where, e.Name, r.Module, r.Output)
					}
				}
			}
		}
	}
}

func imageAllowed(image string, allowed []string) bool {
	ref := image
	if !strings.Contains(strings.SplitN(ref, "/", 2)[0], ".") {
		ref = "docker.io/" + ref // Docker Hub short form
	}
	for _, a := range allowed {
		if ref == a || strings.HasPrefix(ref, strings.TrimSuffix(a, "/")+"/") || strings.HasPrefix(ref, a+":") {
			return true
		}
	}
	return false
}

// topo orders modules dependencies-first, alphabetically among peers, and reports cycles.
func (p *planner) topo() ([]string, error) {
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	var order, stack []string
	var cycle []string
	var visit func(n string) bool
	visit = func(n string) bool {
		color[n] = grey
		stack = append(stack, n)
		for _, d := range p.mods[n].Deps {
			switch color[d] {
			case grey:
				i := slices.Index(stack, d)
				cycle = append(append([]string{}, stack[i:]...), d)
				return false
			case white:
				if !visit(d) {
					return false
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[n] = black
		order = append(order, n)
		return true
	}
	for _, n := range sortedKeys(p.mods) {
		if color[n] == white && !visit(n) {
			return nil, Error{"dependency cycle: " + strings.Join(cycle, " -> ")}
		}
	}
	return order, nil
}

// watched computes, for each module, every path whose change makes it run:
// its own paths, its transitive dependencies' paths and, when it produces files
// for a consumer without any registry to fetch them from, that consumer's paths.
func (p *planner) watched(plan *model.Plan) {
	own := map[string][]string{}
	for _, m := range plan.Modules {
		own[m.Name] = append([]string{m.Path}, m.Watch...)
	}
	set := map[string]map[string]bool{}
	for _, m := range plan.Modules {
		set[m.Name] = map[string]bool{}
		for _, x := range own[m.Name] {
			set[m.Name][x] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, m := range plan.Modules {
			add := func(from string) {
				for x := range set[from] {
					if !set[m.Name][x] {
						set[m.Name][x] = true
						changed = true
					}
				}
			}
			for _, d := range m.Deps {
				add(d)
			}
		}
		for _, m := range plan.Modules {
			for _, c := range m.Consumes {
				if c.Registry {
					continue
				}
				for x := range set[m.Name] {
					if !set[c.From][x] {
						set[c.From][x] = true
						changed = true
					}
				}
			}
		}
	}
	for _, m := range plan.Modules {
		m.Watched = minimalPaths(sortedKeys(set[m.Name]))
	}
}

func (p *planner) secrets(plan *model.Plan) []model.SecretUse {
	uses := map[string]*model.SecretUse{}
	note := func(v model.Value, by string) {
		for _, r := range v.Refs() {
			if r.Kind != placeholder.KindSecret {
				continue
			}
			k := r.Source + "\x00" + r.Key
			u := uses[k]
			if u == nil {
				u = &model.SecretUse{Source: r.Source, Type: p.d.SecretSources[r.Source].Type, Key: r.Key}
				uses[k] = u
			}
			if !slices.Contains(u.UsedBy, by) {
				u.UsedBy = append(u.UsedBy, by)
			}
		}
	}
	for _, m := range plan.Modules {
		for _, e := range m.Env {
			note(e.Value, m.Name)
		}
		for _, r := range append(append([]model.RegistryUse{}, m.Publish...), m.Pull...) {
			for _, a := range r.Auth {
				note(a.Value, m.Name)
			}
		}
	}
	for _, e := range plan.Environments {
		for _, v := range e.Env {
			note(v.Value, "environment "+e.Name)
		}
	}
	for _, v := range plan.ProjectEnv {
		note(v.Value, "project")
	}
	var out []model.SecretUse
	for _, k := range sortedKeys(uses) {
		u := uses[k]
		sort.Strings(u.UsedBy)
		out = append(out, *u)
	}
	return out
}

// --- helpers ---

func clean(p string) string { return path.Clean(strings.ReplaceAll(p, "\\", "/")) }

func cleanAll(ps []string) []string {
	var out []string
	for _, p := range ps {
		out = append(out, clean(p))
	}
	return out
}

func prefixAll(dir string, ps []string) []string {
	var out []string
	for _, p := range ps {
		out = append(out, path.Join(dir, p))
	}
	return out
}

func trimPrefixAll(dir string, ps []string) []string {
	var out []string
	for _, p := range ps {
		out = append(out, strings.TrimPrefix(p, dir+"/"))
	}
	return out
}

func matchesAny(file string, patterns []string) bool {
	for _, pat := range patterns {
		if file == pat {
			return true
		}
		if ok, _ := path.Match(pat, file); ok {
			return true
		}
		// "dist/**" accepts anything below dist/
		if base, found := strings.CutSuffix(pat, "/**"); found && (file == base || strings.HasPrefix(file, base+"/")) {
			return true
		}
	}
	return false
}

// minimalPaths drops paths already covered by a parent directory in the list.
func minimalPaths(ps []string) []string {
	var out []string
	for _, p := range ps {
		covered := false
		for _, q := range ps {
			if q != p && (q == "." || strings.HasPrefix(p, q+"/")) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, p)
		}
	}
	return out
}

func names(list []descriptor.Phase) []string {
	var out []string
	for _, p := range list {
		out = append(out, p.Name)
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
