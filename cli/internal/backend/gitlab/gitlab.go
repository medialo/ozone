// Package gitlab renders the neutral model as GitLab CI:
//
//	.gitlab-ci.yml            entry point: workflow rules, stages, include, o3:advance
//	.o3/gitlab/<module>.yml   one file per module (grouped when the include budget is short)
//
// Jobs are a needs DAG inside three stages: modules, deploy, o3-advance. Module selection is
// static: rules:changes against the merge request target, or against o3/previous on the
// main branch; release branches always build everything.
package gitlab

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"o3/internal/backend"
	"o3/internal/limits"
	"o3/internal/model"
	"o3/internal/placeholder"
	y "o3/internal/yamlout"
)

const (
	entryFile    = ".gitlab-ci.yml"
	moduleDir    = ".o3/gitlab"
	previousRef  = "refs/heads/o3/previous"
	baseImage    = "o3hub/o3-base:1"
	dindImage    = "docker:27-dind"
	stageModules = "modules"
	stageDeploy  = "deploy"
	stageAdvance = "o3-advance"
	mrCond       = `$CI_PIPELINE_SOURCE == "merge_request_event"`
	fullBuild    = `$O3_FULL_BUILD == "true"`
	bootCond     = `$O3_BOOTSTRAP == "true"`
	forcedVar    = "$O3_MODULES" // true when set and not empty
	dockerCLI    = "docker:27-cli"
)

type Backend struct{}

func (Backend) Name() string { return "gitlab" }

type gen struct {
	p      *model.Plan
	l      limits.Profile
	res    *backend.Result
	budget []string
}

type job struct {
	name string
	body *y.Map
}

// Render implements backend.Backend.
func (Backend) Render(p *model.Plan, l limits.Profile) (*backend.Result, error) {
	g := &gen{p: p, l: l, res: &backend.Result{Target: "gitlab"}}

	perModule := map[string][]job{}
	for _, m := range p.Modules {
		perModule[m.Name] = g.moduleJobs(m)
		g.res.Jobs += len(perModule[m.Name])
	}
	g.res.Jobs++ // o3:advance

	// Group modules into files so the include count fits the budget (decision Q35).
	groups := g.group()
	var includes []string
	for i, grp := range groups {
		root := y.NewMap()
		for _, name := range grp {
			for _, j := range perModule[name] {
				root.Set(j.name, j.body)
			}
		}
		file := path.Join(moduleDir, grp[0]+".yml")
		if len(grp) > 1 {
			file = path.Join(moduleDir, fmt.Sprintf("group-%02d.yml", i+1))
		}
		g.write(file, root)
		includes = append(includes, file)
	}
	g.write(entryFile, g.entry())
	g.todos()
	g.checkBudget(len(includes))
	if len(g.budget) > 0 {
		return nil, &backend.BudgetError{Target: "gitlab", Profile: l.Name, Problems: g.budget}
	}
	return g.res, nil
}

func (g *gen) write(file string, root *y.Map) {
	data, err := y.Encode(backend.Header(g.p, "#"), root)
	if err != nil {
		panic(err) // only unsupported value types, a programming error
	}
	if g.l.MaxFileBytes > 0 && len(data) > g.l.MaxFileBytes {
		g.budget = append(g.budget, fmt.Sprintf("%s is %d bytes, max %d", file, len(data), g.l.MaxFileBytes))
	}
	g.res.Files = append(g.res.Files, backend.File{Path: file, Content: data})
}

// group returns modules in topological order, one per file unless the include budget
// (minus nothing: the entry file itself is not an include) forces several per file.
func (g *gen) group() [][]string {
	var names []string
	for _, m := range g.p.Modules {
		names = append(names, m.Name)
	}
	per := 1
	if max := g.l.MaxIncludes; max > 0 && len(names) > max {
		per = (len(names) + max - 1) / max
	}
	var out [][]string
	for i := 0; i < len(names); i += per {
		out = append(out, names[i:min(i+per, len(names))])
	}
	return out
}

func (g *gen) checkBudget(includes int) {
	if max := g.l.MaxIncludes; max > 0 && includes > max {
		g.budget = append(g.budget, fmt.Sprintf("%d included files, max %d", includes, max))
	}
	if max := g.l.MaxJobs; max > 0 && g.res.Jobs > max {
		g.budget = append(g.budget, fmt.Sprintf("%d jobs in the worst case (every module affected), max %d: %s", g.res.Jobs, max, g.jobsPerModule()))
	}
}

func (g *gen) jobsPerModule() string {
	var parts []string
	for _, m := range g.p.Modules {
		n := 0
		for _, ph := range m.Phases {
			if ph.PerEnvironment {
				n += len(g.p.Environments)
			} else {
				n++
			}
		}
		parts = append(parts, fmt.Sprintf("%s=%d", m.Name, n))
	}
	return strings.Join(parts, ", ")
}

// --- entry file ---

func (g *gen) entry() *y.Map {
	wf := y.S(y.M("if", mrCond, "variables", y.M(
		"O3_VERSIONING", "pr",
		"O3_PR_NUMBER", "$CI_MERGE_REQUEST_IID",
	)))
	for _, b := range g.p.Branches {
		wf.Add(y.M("if", branchCond(b), "variables", y.M("O3_VERSIONING", b.Versioning)))
	}
	vars := y.M(
		"O3_PROJECT", g.p.Project,
		"O3_ROOT", "$CI_PROJECT_DIR",
		"O3_FULL_BUILD", y.M("value", "false", "description", "true: build every module, ignoring o3/previous"),
		"O3_MODULES", y.M("value", "", "description", "Run only these modules, comma-separated, and what depends on them (o3/previous does not move)"),
	)
	boot := g.p.Bootstrapped()
	if len(boot) > 0 {
		vars.Set("O3_BOOTSTRAP", y.M("value", "false", "description", "true: only build and push the bootstrap images, with docker alone"))
	}
	root := y.M(
		"workflow", y.M("rules", wf),
		"stages", y.S(stageModules, stageDeploy, stageAdvance),
		"variables", vars,
		"include", y.S(y.M("local", moduleDir+"/*.yml")),
	)
	root.Set("o3:advance", g.advanceJob())
	if len(boot) > 0 {
		root.Set("o3:bootstrap", g.bootstrapJob(boot))
	}
	return root
}

// bootstrapJob builds the bootstrapped images with docker alone (docker:27-cli and dind): the o3
// images it builds may not exist yet. It only runs in a pipeline started with O3_BOOTSTRAP=true.
func (g *gen) bootstrapJob(mods []*model.Module) *y.Map {
	sc := &scope{g: g, m: mods[0], boot: true}
	var script []string
	for _, m := range mods {
		sc.m = m
		script = append(script, backend.BootstrapScript(g.p, m, "$CI_PROJECT_DIR", sc.exportValue)...)
	}
	vars := y.M("DOCKER_HOST", "tcp://docker:2375", "DOCKER_TLS_CERTDIR", "")
	body := y.M("stage", stageModules, "image", dockerCLI, "services", y.S(dindImage), "variables", vars)
	if idt, secrets := sc.secretsBlock(); secrets != nil {
		body.Set("id_tokens", idt)
		body.Set("secrets", secrets)
		for _, kv := range sc.vaultVars() {
			vars.Set(kv[0], kv[1])
		}
	}
	body.Set("script", script)
	body.Set("rules", y.S(y.M("if", bootCond)))
	g.res.Jobs++
	return body
}

// never keeps a job out of special pipelines: the bootstrap run, and (forced) runs by hand.
func (g *gen) neverRules(rules *y.Seq, forced bool) {
	if len(g.p.Bootstrapped()) > 0 {
		rules.Add(y.M("if", bootCond, "when", "never"))
	}
	if forced {
		rules.Add(y.M("if", forcedVar, "when", "never"))
	}
}

// forcedCond matches a pipeline run by hand with O3_MODULES naming a module that makes m run.
func (g *gen) forcedCond(m *model.Module) string {
	names := backend.ForcedBy(g.p, m)
	for i, n := range names {
		names[i] = regexp.QuoteMeta(n)
	}
	return forcedVar + ` =~ /(^|,) *(` + strings.Join(names, "|") + `) *(,|$)/`
}

// advanceJob moves o3/previous to this commit once every automatic job succeeded
// (decision Q55): fast-forward only, serialised by a resource group.
func (g *gen) advanceJob() *y.Map {
	var main model.Branch
	for _, b := range g.p.Branches {
		if b.Main {
			main = b
		}
	}
	script := strings.Join([]string{
		`set -eu`,
		`remote="https://oauth2:${O3_PUSH_TOKEN}@${CI_SERVER_HOST}/${CI_PROJECT_PATH}.git"`,
		`if git fetch --quiet "$remote" o3/previous 2>/dev/null; then`,
		`  if ! git merge-base --is-ancestor FETCH_HEAD "$CI_COMMIT_SHA"; then`,
		`    echo "o3: o3/previous is not an ancestor of $CI_COMMIT_SHA, leaving it in place"; exit 0`,
		`  fi`,
		`fi`,
		`git push --quiet "$remote" "$CI_COMMIT_SHA:refs/heads/o3/previous"`,
		`echo "o3: o3/previous -> $CI_COMMIT_SHA"`,
	}, "\n")
	return y.M(
		"stage", stageAdvance,
		"image", baseImage,
		"variables", y.M("GIT_DEPTH", "0"),
		"resource_group", "o3-previous",
		"rules", g.advanceRules(main),
		"script", y.S(y.Literal(script+"\n")),
	)
}

// A partial run (modules forced by hand) does not prove the commit green.
func (g *gen) advanceRules(main model.Branch) *y.Seq {
	rules := y.S()
	g.neverRules(rules, true)
	return rules.Add(y.M("if", branchCond(main)))
}

// --- module jobs ---

func jobName(m *model.Module, ph *model.Phase, env *model.Environment) string {
	n := m.Name + ":" + ph.Name
	if env != nil {
		n += ":" + env.Name
	}
	return n
}

func (g *gen) moduleJobs(m *model.Module) []job {
	var jobs []job
	for i, ph := range m.Phases {
		if !ph.PerEnvironment {
			if j := g.phaseJob(m, i, nil); j != nil {
				jobs = append(jobs, job{jobName(m, ph, nil), j})
			}
			continue
		}
		for k := range g.p.Environments {
			env := &g.p.Environments[k]
			if j := g.phaseJob(m, i, env); j != nil {
				jobs = append(jobs, job{jobName(m, ph, env), j})
			}
		}
	}
	return jobs
}

func (g *gen) phaseJob(m *model.Module, i int, env *model.Environment) *y.Map {
	ph := m.Phases[i]
	runs := backend.PhaseRuns(g.p, m, ph, env)
	if runs.Empty() {
		return nil
	}
	stage := stageModules
	if ph.PerEnvironment {
		stage = stageDeploy
	}
	sc := &scope{g: g, m: m}
	vars := y.M(
		"O3_MODULE", m.Name,
		"O3_MODULE_PATH", m.Path,
		"O3_PHASE", ph.Name,
		"O3_OUTPUT", "$CI_PROJECT_DIR/.o3-output.env",
	)
	if env != nil {
		vars.Set("O3_ENVIRONMENT", env.Name)
	}
	if m.Version.Mode != "" {
		vars.Set("O3_VERSIONING", m.Version.Mode)
	}
	if m.Dockerfile != "" {
		vars.Set("O3_DOCKERFILE", m.Dockerfile)
	}
	docker := m.Dockerfile != "" && !ph.Always
	if docker {
		vars.Set("DOCKER_HOST", "tcp://docker:2375")
		vars.Set("DOCKER_TLS_CERTDIR", "")
	}
	if ph.Always {
		vars.Set("GIT_DEPTH", "0") // the version suffix needs the last commit touching the module
		vars.Set("O3_WATCH", strings.Join(m.Watched, " "))
	}

	script := []string{`cd "$CI_PROJECT_DIR/` + m.Path + `"`}
	if ph.Always {
		if m.Version.From != "" {
			script = append(script, sc.export("O3_VERSION_FROM", outputRef(g.p, m.Version.From, "version")))
		}
	} else {
		script = append(script, sc.export("O3_VERSION", outputRef(g.p, m.Name, "version")))
	}
	layers := [][]model.EnvVar{m.BaseEnv, g.p.ProjectEnv}
	if env != nil {
		layers = append(layers, env.Env)
	}
	layers = append(layers, m.Env)
	for _, layer := range layers {
		for _, e := range layer {
			script = append(script, sc.exportValue(e.Name, e.Value))
		}
	}
	switch {
	case ph.Name == "publish":
		script = append(script, backend.RegistryLines("O3_PUBLISH_TO", m.Publish, true, sc.exportValue)...)
	case m.Dockerfile != "":
		script = append(script, backend.RegistryLines("O3_PUBLISH_TO", m.Publish, false, sc.exportValue)...)
	}
	script = append(script, backend.RegistryLines("O3_PULL_FROM", m.Pull, true, sc.exportValue)...)
	if m.Dockerfile != "" {
		script = append(script, `export O3_IMAGE_NAME="${O3_IMAGE_NAME:-`+backend.DockerImageName(m)+`}"`)
		script = append(script, `export O3_BUILD_ARGS="`+backend.EnvNames(m)+`"`)
	}
	if !ph.Always && !ph.PerEnvironment {
		script = append(script, sc.consumes()...)
	}
	for _, s := range ph.Steps {
		script = append(script, s.Run.Render(sc.ref(false)))
	}
	if ph.Always {
		prefix := model.OutputVar(m.Name, "")
		script = append(script, fmt.Sprintf(
			`awk -F= 'NF>1{k=toupper($1); sub(/^[^=]*=/,""); print "%s" k "=" $0}' "$O3_OUTPUT" > "$CI_PROJECT_DIR/o3-%s.env"`,
			prefix, m.Name))
	}

	body := y.M("stage", stage, "image", ph.Image)
	if docker {
		body.Set("services", y.S(dindImage))
	}
	if env != nil {
		action := ""
		if ph == backend.FirstPerEnv(m) {
			action = "prepare"
		}
		envMap := y.M("name", env.Name)
		if action != "" {
			envMap.Set("action", action)
		}
		body.Set("environment", envMap)
	}
	body.Set("needs", g.needs(m, i, env))
	body.Set("variables", vars)
	if idt, secrets := sc.secretsBlock(); secrets != nil {
		body.Set("id_tokens", idt)
		body.Set("secrets", secrets)
		for _, kv := range sc.vaultVars() {
			vars.Set(kv[0], kv[1])
		}
	}
	if !ph.Always {
		body.Set("cache", g.cache(m))
	}
	body.Set("script", script)
	switch {
	case ph.Always:
		body.Set("artifacts", y.M("reports", y.M("dotenv", "o3-"+m.Name+".env")))
	case len(ph.Produces) > 0:
		body.Set("artifacts", y.M("paths", ph.Produces, "expire_in", "1 day"))
	}
	body.Set("rules", g.rules(m, ph, runs))
	return body
}

// --- needs ---

type need struct {
	job                 string
	artifacts, optional bool
}

func (g *gen) needs(m *model.Module, i int, env *model.Environment) *y.Seq {
	ph := m.Phases[i]
	var list []need
	add := func(n need) {
		for k := range list {
			if list[k].job == n.job {
				list[k].artifacts = list[k].artifacts || n.artifacts
				list[k].optional = list[k].optional && n.optional
				return
			}
		}
		list = append(list, n)
	}
	// Exact values of the module and of every dependency come from the version jobs (dotenv).
	if !ph.Always {
		add(need{job: m.Name + ":version", artifacts: true})
	}
	for _, d := range m.Deps {
		add(need{job: d + ":version", artifacts: true})
	}
	if ph.Always {
		return toSeq(list)
	}
	// Earlier phases of the module: the previous one for ordering, every producer for its files.
	prev := -1
	for k := i - 1; k >= 0; k-- {
		q := m.Phases[k]
		if q.Always || (q.PerEnvironment && env == nil) {
			continue
		}
		if prev < 0 {
			prev = k
		}
		if k == prev || len(q.Produces) > 0 {
			var qe *model.Environment
			if q.PerEnvironment {
				qe = env
			}
			add(need{job: jobName(m, q, qe), artifacts: len(q.Produces) > 0, optional: true})
		}
	}
	// Promotions: an environment is applied after the previous one.
	if env != nil && ph != backend.FirstPerEnv(m) {
		for k := range g.p.Environments {
			if g.p.Environments[k].Name == env.Name && k > 0 {
				add(need{job: jobName(m, ph, &g.p.Environments[k-1]), optional: true})
			}
		}
	}
	// The first real phase waits for the dependencies' phases.
	if prev < 0 {
		for _, dn := range m.Deps {
			d := g.p.Module(dn)
			for _, q := range d.Phases {
				if !q.Always && !q.PerEnvironment {
					add(need{job: jobName(d, q, nil), optional: true})
				}
			}
		}
	}
	// Files consumed from other modules (decision Q50): absent when the producer did not run.
	if !ph.PerEnvironment {
		for _, c := range m.Consumes {
			add(need{job: c.From + ":" + c.Phase, artifacts: true, optional: true})
		}
	}
	if max := g.l.MaxNeeds; max > 0 && len(list) > max {
		g.budget = append(g.budget, fmt.Sprintf("job %s needs %d jobs, max %d", jobName(m, ph, env), len(list), max))
	}
	return toSeq(list)
}

func toSeq(list []need) *y.Seq {
	s := y.S()
	for _, n := range list {
		e := y.M("job", n.job).Flow()
		if !n.artifacts {
			e.Set("artifacts", false)
		}
		if n.optional {
			e.Set("optional", true)
		}
		s.Add(e)
	}
	return s
}

// --- rules ---

func branchCond(b model.Branch) string {
	if backend.IsGlob(b.Pattern) {
		return "$CI_COMMIT_BRANCH =~ /" + backend.BranchRegex(b.Pattern) + "/"
	}
	return `$CI_COMMIT_BRANCH == "` + b.Pattern + `"`
}

func (g *gen) changePaths(m *model.Module) []string {
	var ps []string
	for _, w := range m.Watched {
		ps = append(ps, backend.DirGlob(w, backend.LooksLikeFile))
	}
	ps = append(ps, "o3.yaml", entryFile, moduleDir+"/**/*")
	ps = append(ps, g.p.ProjectWatch...)
	return ps
}

func (g *gen) rules(m *model.Module, ph *model.Phase, runs backend.Runs) *y.Seq {
	rules := y.S()
	paths := g.changePaths(m)
	when := func(r *y.Map, manual bool) *y.Map {
		if manual {
			// In rules, manual jobs default to allow_failure: false, which blocks the pipeline
			// and would keep o3:advance from moving o3/previous while a promotion waits.
			r.Set("when", "manual")
			r.Set("allow_failure", true)
		}
		return r
	}
	g.neverRules(rules, false)
	if runs.MR {
		if ph.Always {
			rules.Add(y.M("if", mrCond))
		} else {
			rules.Add(y.M("if", mrCond, "changes", y.M("paths", paths)))
		}
	}
	if !ph.Always && len(runs.Branches) > 0 {
		// Run by hand with O3_MODULES: the named modules and what depends on them, nothing else.
		forced := g.forcedCond(m)
		for _, br := range runs.Branches {
			rules.Add(when(y.M("if", branchCond(br.Branch)+" && "+forced), br.Manual))
		}
		rules.Add(y.M("if", forcedVar, "when", "never"))
	}
	for _, br := range runs.Branches {
		cond := branchCond(br.Branch)
		switch {
		case ph.Always || !br.Branch.Main:
			// version always runs; non-main tracked branches (releases) build everything (Q60)
			rules.Add(when(y.M("if", cond), br.Manual))
		default:
			rules.Add(when(y.M("if", cond+" && "+fullBuild), br.Manual))
			rules.Add(when(y.M("if", cond, "changes", y.M("paths", paths, "compare_to", previousRef)), br.Manual))
		}
	}
	return rules
}

// --- cache ---

func (g *gen) cache(m *model.Module) *y.Map {
	if len(m.Cache.Paths) == 0 {
		return nil
	}
	keys := m.Cache.Key
	if len(keys) > 2 {
		g.res.Gaps = append(g.res.Gaps, backend.Gap{Target: "gitlab", Module: m.Name, Concept: "cache",
			Reason: fmt.Sprintf("GitLab hashes at most 2 files into a cache key; kept %v, ignored %v", keys[:2], keys[2:])})
		keys = keys[:2]
	}
	c := y.M("paths", m.Cache.Paths)
	if len(keys) > 0 {
		c = y.M("key", y.M("files", keys, "prefix", m.Name), "paths", m.Cache.Paths)
	}
	return c
}

// --- values, secrets and registries, rendered for one job ---

type scope struct {
	g       *gen
	m       *model.Module
	boot    bool                       // bootstrap run: an output is the image another bootstrapped module pushed
	secrets map[string]placeholder.Ref // by variable name
}

func outputRef(p *model.Plan, module, output string) model.Value {
	v, _ := model.NewValue("${" + module + "." + output + "}")
	return v
}

func (s *scope) export(name string, v model.Value) string { return s.exportValue(name, v) }

func (s *scope) exportValue(name string, v model.Value) string {
	return "export " + name + `="` + v.Render(s.ref(true)) + `"`
}

// ref renders references as shell variables. quoted: literal text goes inside double quotes.
func (s *scope) ref(quoted bool) func(placeholder.Ref) string {
	lit := func(t string) string {
		if quoted {
			return backend.ShellQuote(t)
		}
		return t
	}
	return func(r placeholder.Ref) string {
		switch r.Kind {
		case placeholder.KindOutput:
			owner := s.g.p.Module(r.Module).Outputs[r.Output]
			if owner == "" {
				owner = r.Module
			}
			if s.boot {
				return lit(backend.BootstrapRef(s.g.p, s.g.p.Module(owner)))
			}
			return "${" + model.OutputVar(owner, r.Output) + "}"
		case placeholder.KindSecret:
			return "${" + s.secretVar(r) + "}"
		case placeholder.KindContext:
			if r.Scope == "project" {
				return lit(s.g.p.Project)
			}
			return lit(s.m.Name)
		}
		return ""
	}
}

// secretVar maps a secret reference to the variable holding it in the job.
func (s *scope) secretVar(r placeholder.Ref) string {
	src := s.g.p.SecretSourceType(r.Source)
	if src == "native" {
		return r.Key // a GitLab CI/CD variable of that name
	}
	name := "O3_SECRET_" + model.EnvName(r.Source) + "_" + model.EnvName(r.Key)
	if s.secrets == nil {
		s.secrets = map[string]placeholder.Ref{}
	}
	s.secrets[name] = r
	return name
}

// secretsBlock renders the GitLab secrets: keyword for non-native sources.
func (s *scope) secretsBlock() (*y.Map, *y.Map) {
	if len(s.secrets) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(s.secrets))
	for n := range s.secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	tokens := y.NewMap()
	secrets := y.NewMap()
	for _, n := range names {
		r := s.secrets[n]
		src := s.g.p.SecretSource(r.Source)
		switch src.Type {
		case "vault":
			p, field, _ := strings.Cut(r.Key, "#")
			if field == "" {
				p, field = path.Dir(p), path.Base(p)
			}
			mount := src.Params["mount"]
			if mount == "" {
				mount = "secret"
			}
			tok := "O3_ID_TOKEN_" + model.EnvName(r.Source)
			if src.Params["url"] != "" {
				tokens.Set(tok, y.M("aud", src.Params["url"]))
			}
			secrets.Set(n, y.M("vault", p+"/"+field+"@"+mount, "file", false, "token", "$"+tok))
		default:
			s.g.res.Gaps = append(s.g.res.Gaps, backend.Gap{Target: "gitlab", Module: s.m.Name, Concept: "secret",
				Reason: fmt.Sprintf("secret source %q of type %s is not generated in V1: define the CI/CD variable %s yourself", r.Source, src.Type, n)})
		}
	}
	return tokens, secrets
}

// vaultVars configures GitLab's Vault integration from the source declared in o3.yaml.
// GitLab reads one Vault server per job: two Vault sources in the same job are a gap.
func (s *scope) vaultVars() [][2]string {
	var sources []string
	for _, r := range s.secrets {
		if s.g.p.SecretSourceType(r.Source) == "vault" && !slices.Contains(sources, r.Source) {
			sources = append(sources, r.Source)
		}
	}
	if len(sources) == 0 {
		return nil
	}
	sort.Strings(sources)
	if len(sources) > 1 {
		s.g.res.Gaps = append(s.g.res.Gaps, backend.Gap{Target: "gitlab", Module: s.m.Name, Concept: "secret",
			Reason: fmt.Sprintf("GitLab reads one Vault server per job, the module uses %v: only %s is configured", sources, sources[0])})
	}
	src := s.g.p.SecretSource(sources[0])
	var out [][2]string
	for _, kv := range [][2]string{{"VAULT_SERVER_URL", "url"}, {"VAULT_AUTH_ROLE", "role"}, {"VAULT_AUTH_PATH", "authPath"}} {
		if v := src.Params[kv[1]]; v != "" {
			out = append(out, [2]string{kv[0], v})
		}
	}
	return out
}

// consumes exports the O3_SOURCE_* variables of decision Q53 and decides local vs registry.
func (s *scope) consumes() []string {
	var out []string
	single := len(s.m.Consumes) == 1
	for _, c := range s.m.Consumes {
		src := s.g.p.Module(c.From)
		dir := path.Join(src.Path, staticDir(c.Files[0]))
		var lines []string
		set := func(k, v string) { lines = append(lines, `export O3_SOURCE_`+model.EnvName(c.From)+`_`+k+`="`+v+`"`) }
		set("MODULE", c.From)
		set("VERSION", "${"+model.OutputVar(c.From, "version")+"}")
		set("DIR", dir)
		if _, ok := src.Outputs["artifact"]; ok {
			set("ARTIFACT", "${"+model.OutputVar(src.Outputs["artifact"], "artifact")+"}")
		}
		if len(src.Publish) > 0 {
			set("REGISTRY_ID", src.Publish[0].ID)
			set("REGISTRY_URL", backend.ShellQuote(src.Publish[0].URL))
			set("REGISTRY_TYPE", src.Publish[0].Type)
		}
		mode := `O3_SOURCE_` + model.EnvName(c.From) + `_MODE`
		lines = append(lines, fmt.Sprintf(`if [ -n "$(ls -A "$CI_PROJECT_DIR/%s" 2>/dev/null)" ]; then export %s=local; else export %s=registry; fi`, dir, mode, mode))
		if single {
			for _, k := range []string{"MODULE", "VERSION", "DIR", "ARTIFACT", "REGISTRY_ID", "REGISTRY_URL", "REGISTRY_TYPE", "MODE"} {
				lines = append(lines, `export O3_SOURCE_`+k+`="${O3_SOURCE_`+model.EnvName(c.From)+`_`+k+`:-}"`)
			}
		}
		out = append(out, lines...)
	}
	return out
}

// staticDir is the directory part of a pattern before its first wildcard: target/*.jar -> target.
func staticDir(pattern string) string {
	var parts []string
	for _, seg := range strings.Split(pattern, "/") {
		if strings.ContainsAny(seg, "*?[") {
			break
		}
		parts = append(parts, seg)
	}
	if len(parts) == len(strings.Split(pattern, "/")) {
		parts = parts[:len(parts)-1] // a plain file: its directory
	}
	return strings.Join(parts, "/")
}

// --- report items ---

func (g *gen) todos() {
	add := func(s string) { g.res.Todos = append(g.res.Todos, backend.Todo{Target: "gitlab", What: s}) }
	add("Create the masked, protected CI/CD variable O3_PUSH_TOKEN (project access token, write_repository) used by o3:advance to move o3/previous.")
	add("Bootstrap o3/previous once on the repository's root commit, so the first main pipeline builds everything: " +
		"git push origin $(git rev-list --max-parents=0 HEAD | tail -n1):refs/heads/o3/previous")
	for _, e := range g.p.Environments {
		if e.Approval {
			add(fmt.Sprintf("Protect the environment %q and set its approvers (Settings > CI/CD > Protected environments).", e.Name))
		}
	}
	docker := false
	for _, m := range g.p.Modules {
		docker = docker || m.Dockerfile != ""
	}
	if docker {
		add("Docker modules use docker:dind: the runner must allow privileged containers.")
	}
	if boot := g.p.Bootstrapped(); len(boot) > 0 {
		var refs []string
		for _, m := range boot {
			refs = append(refs, backend.BootstrapRef(g.p, m))
		}
		add("Before the first pipeline (and to repair a broken image), run a pipeline on " + g.p.MainBranch +
			" with the variable O3_BOOTSTRAP=true (Build > Pipelines > Run pipeline): it builds and pushes " + strings.Join(refs, ", ") + ".")
	}
	add("To run chosen modules by hand, run a pipeline with the variable O3_MODULES (comma-separated): what depends on them runs too, o3/previous does not move.")
	var native []string
	vault := false
	for _, s := range g.p.Secrets {
		switch s.Type {
		case "native":
			native = append(native, s.Key)
		case "vault":
			vault = true
		}
	}
	if len(native) > 0 {
		slices.Sort(native)
		add("Create the CI/CD variables: " + strings.Join(slices.Compact(native), ", ") + ".")
	}
	if vault {
		add("Vault secrets use GitLab's native integration (Premium tier). The server URL and role come from o3.yaml; " +
			"configure Vault's JWT auth to trust this GitLab instance (bound_audiences = the Vault url).")
	}
}
