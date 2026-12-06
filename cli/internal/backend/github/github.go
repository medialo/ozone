// Package github renders the neutral model as GitHub Actions:
//
//	.github/workflows/o3.yml            entry: triggers, change detection, one caller job per
//	                                    module, promotions (protected environments), o3-advance
//	.github/workflows/o3--<module>.yml  one reusable workflow per module (flat: GitHub refuses
//	                                    sub-directories), holding every automatic job
//
// Promotions live in the entry workflow on purpose: a job waiting for an environment approval
// keeps its workflow running, and o3/previous must move as soon as the automatic jobs succeed.
package github

import (
	"fmt"
	"path"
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
	workflowDir   = ".github/workflows"
	entryFile     = workflowDir + "/o3.yml"
	bootstrapFile = workflowDir + "/o3-bootstrap.yml"
	runner        = "ubuntu-latest"
	// v6 (>= 6.0.3) detects SHA-256 repositories; older versions init a SHA-1 repository and
	// fail with "mismatched algorithms: client sha1; server sha256".
	checkout      = "actions/checkout@v6"
	cacheAction   = "actions/cache@v4"
	uploadAction  = "actions/upload-artifact@v4"
	downAction    = "actions/download-artifact@v4"
	vaultAction   = "hashicorp/vault-action@v3"
	keepFile      = ".o3-artifact-root" // uploaded with every artifact so paths are kept from the repo root
	prCond        = "github.event_name == 'pull_request'"
	dockerSocket  = "/var/run/docker.sock:/var/run/docker.sock"
	outputPrefix  = "o3"
	changesJob    = "o3-changes"
	advanceJob    = "o3-advance"
	versionJobID  = "version"
	affectedInput = "affected"
)

type Backend struct{}

func (Backend) Name() string { return "github" }

type gen struct {
	p      *model.Plan
	l      limits.Profile
	res    *backend.Result
	budget []string
}

// Render implements backend.Backend.
func (Backend) Render(p *model.Plan, l limits.Profile) (*backend.Result, error) {
	g := &gen{p: p, l: l, res: &backend.Result{Target: "github"}}
	if max := l.MaxReusableWorkflows; max > 0 && len(p.Modules) > max {
		g.budget = append(g.budget, fmt.Sprintf("%d modules need %d reusable workflows, max %d (grouping modules per workflow is not implemented for GitHub yet)", len(p.Modules), len(p.Modules), max))
	}
	for _, m := range p.Modules {
		g.write(moduleFile(m), g.moduleWorkflow(m))
	}
	g.write(entryFile, g.entry())
	if boot := p.Bootstrapped(); len(boot) > 0 {
		g.write(bootstrapFile, g.bootstrap(boot))
		g.res.Jobs++
	}
	g.todos()
	if len(g.budget) > 0 {
		return nil, &backend.BudgetError{Target: "github", Profile: l.Name, Problems: g.budget}
	}
	sort.Slice(g.res.Files, func(i, j int) bool { return g.res.Files[i].Path < g.res.Files[j].Path })
	return g.res, nil
}

func moduleFile(m *model.Module) string { return workflowDir + "/o3--" + m.Name + ".yml" }

func (g *gen) write(file string, root *y.Map) {
	data, err := y.Encode(backend.Header(g.p, "#"), root)
	if err != nil {
		panic(err)
	}
	if g.l.MaxFileBytes > 0 && len(data) > g.l.MaxFileBytes {
		g.budget = append(g.budget, fmt.Sprintf("%s is %d bytes, max %d", file, len(data), g.l.MaxFileBytes))
	}
	g.res.Files = append(g.res.Files, backend.File{Path: file, Content: data})
}

// callerID is the entry job calling a module's workflow (job ids must start with a letter).
func callerID(module string) string {
	if module[0] >= '0' && module[0] <= '9' {
		return "m" + module
	}
	return module
}

func jobID(ph *model.Phase, env *model.Environment) string {
	if env != nil {
		return ph.Name + "-" + env.Name
	}
	return ph.Name
}

func artifactName(m *model.Module, ph *model.Phase, env *model.Environment) string {
	return "o3-" + m.Name + "-" + jobID(ph, env)
}

// --- conditions ---

func branchCond(b model.Branch) (string, bool) {
	if !backend.IsGlob(b.Pattern) {
		return "github.ref == 'refs/heads/" + b.Pattern + "'", true
	}
	if prefix, ok := strings.CutSuffix(b.Pattern, "*"); ok && !backend.IsGlob(prefix) {
		return "startsWith(github.ref, 'refs/heads/" + prefix + "')", true
	}
	return "", false
}

// runsCond renders where a job runs. manual selects the promotion runs (entry workflow),
// otherwise the automatic ones (module workflow). It returns false when nothing matches.
func (g *gen) runsCond(m *model.Module, runs backend.Runs, manual bool) (string, bool) {
	var parts []string
	if runs.MR && !manual {
		parts = append(parts, prCond)
	}
	for _, br := range runs.Branches {
		if br.Manual != manual {
			continue
		}
		c, ok := branchCond(br.Branch)
		if !ok {
			g.gap(m.Name, "trigger", fmt.Sprintf("branch pattern %q cannot be expressed in GitHub expressions (only exact names and prefix/* are supported)", br.Branch.Pattern))
			continue
		}
		parts = append(parts, "(github.event_name != 'pull_request' && "+c+")")
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, " || "), true
}

func (g *gen) gap(module, concept, reason string) {
	for _, x := range g.res.Gaps {
		if x.Module == module && x.Concept == concept && x.Reason == reason {
			return
		}
	}
	g.res.Gaps = append(g.res.Gaps, backend.Gap{Target: "github", Module: module, Concept: concept, Reason: reason})
}

// --- entry workflow ---

func (g *gen) entry() *y.Map {
	var branches []string
	for _, b := range g.p.Branches {
		branches = append(branches, b.Pattern)
	}
	root := y.M(
		"name", "o3",
		"on", y.M(
			"pull_request", y.M("types", y.S("opened", "synchronize", "reopened")),
			"push", y.M("branches", branches),
			"workflow_dispatch", y.M("inputs", y.M(
				"full_build", y.M(
					"description", "Build every module, ignoring o3/previous",
					"type", "boolean",
					"default", false,
				),
				"modules", y.M(
					"description", "Run only these modules, comma-separated, and what depends on them (o3/previous does not move)",
					"type", "string",
					"default", "",
				),
			)),
		),
		"permissions", y.M("contents", "read"),
	)

	jobs := y.NewMap()
	jobs.Set(changesJob, g.changes())
	for _, m := range g.p.Modules {
		jobs.Set(callerID(m.Name), g.caller(m))
	}
	for _, m := range g.p.Modules {
		for _, pj := range g.promotions(m) {
			jobs.Set(pj.id, pj.body)
			g.res.Jobs++
		}
	}
	jobs.Set(advanceJob, g.advance())
	g.res.Jobs += 2
	root.Set("jobs", jobs)
	return root
}

// changes decides which modules are affected (decision Q21/Q52/Q55/Q58/Q60):
// PR against the merge base, main against o3/previous, everything else (releases,
// missing or rewritten pointer, manual full build) builds everything.
func (g *gen) changes() *y.Map {
	main := g.p.MainBranch
	var lines []string
	var names, cases []string
	for _, m := range g.p.Modules {
		names = append(names, m.Name)
		cases = append(cases, `    `+m.Name+`) changed+="`+m.Path+`"$'\n' ;;`)
	}
	lines = append(lines,
		`set -euo pipefail`,
		`full=false; base=""; changed=""`,
		// Modules forced by hand count as a change of their paths: what depends on them runs too.
		`if [ -n "$MODULES" ]; then`,
		`  for name in $(printf '%s' "$MODULES" | tr ',' ' '); do`,
		`    case "$name" in`,
	)
	lines = append(lines, cases...)
	lines = append(lines,
		`    *) echo "o3: unknown module '$name' (modules: `+strings.Join(names, ", ")+`)"; exit 1 ;;`,
		`    esac`,
		`  done`,
		`  echo "o3: modules run by hand: $MODULES"`,
		`elif [ "$EVENT" = pull_request ]; then`,
		`  git fetch --quiet origin "$BASE_REF"`,
		`  base=$(git merge-base FETCH_HEAD HEAD)`,
		`elif [ "$REF" = "refs/heads/`+main+`" ] && [ "$FULL_BUILD" != true ]; then`,
		`  if git fetch --quiet origin o3/previous 2>/dev/null && git merge-base --is-ancestor FETCH_HEAD HEAD; then`,
		`    base=$(git rev-parse FETCH_HEAD)`,
		`  else`,
		`    echo "o3: o3/previous is missing or not an ancestor: full build"; full=true`,
		`  fi`,
		`else`,
		`  full=true`,
		`fi`,
		`[ "$full" = true ] || [ -z "$base" ] || changed=$(git diff --name-only "$base" HEAD)`,
		`affected() {`,
		`  [ "$full" = true ] && return 0`,
		`  for p in "$@"; do`,
		`    while IFS= read -r f; do`,
		`      [ -n "$f" ] || continue`,
		`      case "$f" in "$p"|"$p"/*) return 0 ;; esac`,
		`    done <<< "$changed"`,
		`  done`,
		`  return 1`,
		`}`,
		`out() { if affected "${@:2}"; then echo "$1=true"; else echo "$1=false"; fi >> "$GITHUB_OUTPUT"; }`,
	)
	global := append([]string{"o3.yaml", entryFile}, g.p.ProjectWatch...)
	outputs := y.NewMap()
	for _, m := range g.p.Modules {
		paths := append(append([]string{}, m.Watched...), global...)
		paths = append(paths, moduleFile(m))
		lines = append(lines, "out "+m.Name+" "+strings.Join(paths, " "))
		outputs.Set(m.Name, "${{ steps.changes.outputs."+m.Name+" }}")
	}
	lines = append(lines,
		`case "$EVENT" in pull_request) echo "versioning=pr" ;; *)`,
	)
	versioning := `  versioning=suffix`
	for _, b := range g.p.Branches {
		c := `[ "$REF" = "refs/heads/` + b.Pattern + `" ]`
		if backend.IsGlob(b.Pattern) {
			c = `[[ "$REF" == refs/heads/` + b.Pattern + ` ]]`
		}
		versioning += "; " + c + " && versioning=" + b.Versioning
	}
	lines = append(lines, versioning, `  echo "versioning=$versioning" ;; esac >> "$GITHUB_OUTPUT"`)
	outputs.Set("versioning", "${{ steps.changes.outputs.versioning }}")

	return y.M(
		"runs-on", runner,
		"outputs", outputs,
		"steps", y.S(
			y.M("uses", checkout, "with", y.M("fetch-depth", 0)),
			y.M("id", "changes",
				"shell", "bash",
				"env", y.M(
					"EVENT", "${{ github.event_name }}",
					"REF", "${{ github.ref }}",
					"BASE_REF", "${{ github.base_ref }}",
					"FULL_BUILD", "${{ inputs.full_build }}",
					"MODULES", "${{ inputs.modules }}",
				),
				"run", y.Literal(strings.Join(lines, "\n")+"\n")),
		),
	)
}

// caller runs a module's reusable workflow. It always runs: the version job inside must
// provide the module's exact values even when the module is not affected.
func (g *gen) caller(m *model.Module) *y.Map {
	needs := []string{changesJob}
	for _, d := range m.Deps {
		needs = append(needs, callerID(d))
	}
	with := y.M(
		affectedInput, "${{ needs."+changesJob+".outputs."+m.Name+" == 'true' }}",
		"versioning", "${{ needs."+changesJob+".outputs.versioning }}",
	)
	for _, in := range g.inputs(m) {
		with.Set(in.name, "${{ needs."+callerID(in.module)+".outputs."+in.output+" }}")
	}
	body := y.M("needs", needs, "uses", "./"+moduleFile(m), "with", with, "secrets", "inherit")
	if g.usesVault(m) {
		body.Set("permissions", y.M("contents", "read", "id-token", "write"))
	}
	return body
}

// advance moves o3/previous once every module workflow succeeded on the main branch.
func (g *gen) advance() *y.Map {
	var needs []string
	for _, m := range g.p.Modules {
		needs = append(needs, callerID(m.Name))
	}
	script := strings.Join([]string{
		`set -eu`,
		`if git fetch --quiet origin o3/previous 2>/dev/null && ! git merge-base --is-ancestor FETCH_HEAD HEAD; then`,
		`  echo "o3: o3/previous is not an ancestor of $GITHUB_SHA, leaving it in place"; exit 0`,
		`fi`,
		`git push --quiet origin "HEAD:refs/heads/o3/previous"`,
		`echo "o3: o3/previous -> $GITHUB_SHA"`,
	}, "\n")
	return y.M(
		"needs", needs,
		// A partial run (modules forced by hand) does not prove the commit green.
		"if", "github.event_name != 'pull_request' && github.ref == 'refs/heads/"+g.p.MainBranch+"' && !inputs.modules",
		"runs-on", runner,
		"permissions", y.M("contents", "write"),
		"concurrency", y.M("group", "o3-previous", "cancel-in-progress", false),
		"steps", y.S(
			y.M("uses", checkout, "with", y.M("fetch-depth", 0)),
			y.M("run", y.Literal(script+"\n")),
		),
	)
}

// bootstrap is the manual run that builds the bootstrapped images with docker alone. It runs on
// the runner itself, without container: the o3 images it builds may not exist yet.
func (g *gen) bootstrap(mods []*model.Module) *y.Map {
	ctx := &values{g: g, m: mods[0], boot: true}
	var runs []*y.Map
	for _, m := range mods {
		ctx.m = m
		script := backend.BootstrapScript(g.p, m, "$GITHUB_WORKSPACE", ctx.export)
		runs = append(runs, y.M("name", "bootstrap "+m.Name, "shell", "sh",
			"run", y.Literal("set -eu\n"+strings.Join(script, "\n")+"\n")))
	}
	steps := y.S(y.M("uses", checkout))
	if v := ctx.vaultStep(); v != nil {
		steps.Add(v)
	}
	for _, r := range runs {
		steps.Add(r)
	}
	job := y.M("runs-on", runner)
	if len(ctx.vault) > 0 {
		job.Set("permissions", y.M("contents", "read", "id-token", "write"))
	}
	env := y.NewMap()
	for _, v := range ctx.usedVars() {
		env.Set(v[0], v[1])
	}
	job.Set("env", env)
	job.Set("steps", steps)
	return y.M(
		"name", "o3 · bootstrap",
		"on", "workflow_dispatch",
		"permissions", y.M("contents", "read"),
		"jobs", y.M("bootstrap", job),
	)
}

type entryJob struct {
	id   string
	body *y.Map
}

// promotions: per-environment phases (after the dry run) on environments a branch only
// reaches by promotion, guarded by the environment's protection rules.
func (g *gen) promotions(m *model.Module) []entryJob {
	var out []entryJob
	first := backend.FirstPerEnv(m)
	for i, ph := range m.Phases {
		if !ph.PerEnvironment || ph == first {
			continue
		}
		var prevID string
		for k := range g.p.Environments {
			env := &g.p.Environments[k]
			runs := backend.PhaseRuns(g.p, m, ph, env)
			cond, ok := g.runsCond(m, runs, true)
			if !ok {
				continue
			}
			id := callerID(m.Name) + "-" + jobID(ph, env)
			needs := []string{changesJob, callerID(m.Name)}
			for _, d := range m.Deps {
				needs = append(needs, callerID(d))
			}
			if prevID != "" {
				needs = append(needs, prevID)
			}
			ctx := &values{g: g, m: m, entry: true}
			body := y.M(
				"needs", needs,
				// skipped needs (the previous environment was automatic on this branch) must not skip us
				"if", "${{ !cancelled() && !failure() && needs."+changesJob+".outputs."+m.Name+" == 'true' && ("+cond+") }}",
			)
			if g.usesVault(m) {
				body.Set("permissions", y.M("contents", "read", "id-token", "write"))
			}
			g.jobBody(body, m, i, env, ctx)
			out = append(out, entryJob{id, body})
			prevID = id
		}
	}
	return out
}

// --- module workflow ---

type input struct{ name, module, output string }

// inputs are the other modules' outputs a module uses, each passed by the caller.
func (g *gen) inputs(m *model.Module) []input {
	seen := map[string]input{}
	add := func(owner, output string) {
		if owner == m.Name {
			return
		}
		n := model.OutputVar(owner, output)
		seen[n] = input{name: n, module: owner, output: output}
	}
	refs := func(v model.Value) {
		for _, r := range v.Refs() {
			if r.Kind == placeholder.KindOutput {
				add(g.p.Module(r.Module).Outputs[r.Output], r.Output)
			}
		}
	}
	for _, e := range m.Env {
		refs(e.Value)
	}
	for _, ph := range m.Phases {
		for _, s := range ph.Steps {
			refs(s.Run)
		}
	}
	if m.Version.From != "" {
		add(m.Version.From, "version")
	}
	for _, c := range m.Consumes {
		src := g.p.Module(c.From)
		add(c.From, "version")
		if owner, ok := src.Outputs["artifact"]; ok {
			add(owner, "artifact")
		}
	}
	var out []input
	for _, k := range sortedKeys(seen) {
		out = append(out, seen[k])
	}
	return out
}

func (g *gen) moduleWorkflow(m *model.Module) *y.Map {
	inputs := y.M(
		affectedInput, y.M("type", "boolean", "required", true),
		"versioning", y.M("type", "string", "required", true),
	)
	for _, in := range g.inputs(m) {
		inputs.Set(in.name, y.M("type", "string", "required", true))
	}
	outputs := y.NewMap()
	var version *model.Phase
	for _, ph := range m.Phases {
		if ph.Always {
			version = ph
		}
	}
	for _, o := range version.Outputs {
		outputs.Set(o, y.M("value", "${{ jobs."+versionJobID+".outputs."+o+" }}"))
	}
	jobs := y.NewMap()
	for i, ph := range m.Phases {
		envs := []*model.Environment{nil}
		if ph.PerEnvironment {
			envs = nil
			for k := range g.p.Environments {
				envs = append(envs, &g.p.Environments[k])
			}
		}
		for _, env := range envs {
			runs := backend.PhaseRuns(g.p, m, ph, env)
			cond, ok := g.runsCond(m, runs, false)
			if !ok {
				continue
			}
			body := y.NewMap()
			if needs := g.needs(m, i, env); len(needs) > 0 {
				body.Set("needs", needs)
			}
			if !ph.Always {
				body.Set("if", "${{ inputs."+affectedInput+" && ("+cond+") }}")
			}
			ctx := &values{g: g, m: m}
			g.jobBody(body, m, i, env, ctx)
			jobs.Set(jobID(ph, env), body)
			g.res.Jobs++
		}
	}
	return y.M(
		"name", "o3 · "+m.Name,
		"on", y.M("workflow_call", y.M("inputs", inputs, "outputs", outputs)),
		"jobs", jobs,
	)
}

// needs inside a module workflow: the version job, the previous phase, every earlier producer.
func (g *gen) needs(m *model.Module, i int, env *model.Environment) []string {
	ph := m.Phases[i]
	if ph.Always {
		return nil
	}
	var out []string
	add := func(id string) {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	add(versionJobID)
	prev := -1
	for k := i - 1; k >= 0; k-- {
		q := m.Phases[k]
		if q.Always || (q.PerEnvironment && env == nil) {
			continue
		}
		var qe *model.Environment
		if q.PerEnvironment {
			qe = env
		}
		if prev < 0 {
			prev = k
		}
		if k == prev || len(q.Produces) > 0 {
			add(jobID(q, qe))
		}
	}
	// An automatic apply after another automatic environment (e.g. dev then staging on a branch
	// deploying both) follows the order of the environments list.
	if env != nil && ph != backend.FirstPerEnv(m) {
		for k := range g.p.Environments {
			if g.p.Environments[k].Name == env.Name && k > 0 {
				prevEnv := &g.p.Environments[k-1]
				runs := backend.PhaseRuns(g.p, m, ph, prevEnv)
				if _, ok := g.runsCond(m, runs, false); ok {
					add(jobID(ph, prevEnv))
				}
			}
		}
	}
	return out
}

// jobBody fills what module jobs and promotion jobs share: container, env, steps.
func (g *gen) jobBody(body *y.Map, m *model.Module, i int, env *model.Environment, ctx *values) {
	ph := m.Phases[i]
	body.Set("runs-on", runner)
	if env != nil && (ctx.entry || ph != backend.FirstPerEnv(m)) {
		body.Set("environment", env.Name)
	}
	container := y.M("image", ph.Image)
	docker := m.Dockerfile != "" && !ph.Always
	if docker {
		container.Set("volumes", y.S(dockerSocket))
	}
	body.Set("container", container)
	if ph.Always {
		outs := y.NewMap()
		for _, o := range ph.Outputs {
			outs.Set(o, "${{ steps.o3.outputs."+o+" }}")
		}
		body.Set("outputs", outs)
	}

	envMap := y.M(
		"O3_PROJECT", g.p.Project,
		"O3_MODULE", m.Name,
		"O3_MODULE_PATH", m.Path,
		"O3_PHASE", ph.Name,
		"O3_ROOT", "${{ github.workspace }}",
		"O3_OUTPUT", "${{ github.workspace }}/.o3-output.env",
		"O3_VERSIONING", ctx.versioning(),
		"O3_PR_NUMBER", "${{ github.event.pull_request.number }}",
	)
	if m.Version.Mode != "" {
		envMap.Set("O3_VERSIONING", m.Version.Mode)
	}
	if env != nil {
		envMap.Set("O3_ENVIRONMENT", env.Name)
	}
	if m.Dockerfile != "" {
		envMap.Set("O3_DOCKERFILE", m.Dockerfile)
	}
	if ph.Always {
		envMap.Set("O3_WATCH", strings.Join(m.Watched, " "))
	}

	script := []string{`cd "$GITHUB_WORKSPACE/` + m.Path + `"`}
	if ph.Always {
		script = append([]string{`git config --global --add safe.directory "$GITHUB_WORKSPACE"`}, script...)
		if m.Version.From != "" {
			script = append(script, ctx.export("O3_VERSION_FROM", mustValue("${"+m.Version.From+".version}")))
		}
	} else {
		script = append(script, `export O3_VERSION="${`+model.OutputVar(m.Name, "version")+`}"`)
	}
	layers := [][]model.EnvVar{m.BaseEnv, g.p.ProjectEnv}
	if env != nil {
		layers = append(layers, env.Env)
	}
	layers = append(layers, m.Env)
	for _, layer := range layers {
		for _, e := range layer {
			script = append(script, ctx.export(e.Name, e.Value))
		}
	}
	switch {
	case ph.Name == "publish":
		script = append(script, backend.RegistryLines("O3_PUBLISH_TO", m.Publish, true, ctx.export)...)
	case m.Dockerfile != "":
		script = append(script, backend.RegistryLines("O3_PUBLISH_TO", m.Publish, false, ctx.export)...)
	}
	script = append(script, backend.RegistryLines("O3_PULL_FROM", m.Pull, true, ctx.export)...)
	if m.Dockerfile != "" {
		script = append(script, `export O3_IMAGE_NAME="${O3_IMAGE_NAME:-`+backend.DockerImageName(m)+`}"`)
		script = append(script, `export O3_BUILD_ARGS="`+backend.EnvNames(m)+`"`)
	}
	if !ph.Always && !ph.PerEnvironment {
		script = append(script, ctx.consumes()...)
	}
	for _, s := range ph.Steps {
		script = append(script, s.Run.Render(ctx.ref(false)))
	}
	if ph.Always {
		script = append(script, `cat "$O3_OUTPUT" >> "$GITHUB_OUTPUT"`)
	}

	// Values: the module's own version from the version job, the others from inputs/needs.
	if !ph.Always {
		envMap.Set(model.OutputVar(m.Name, "version"), ctx.own("version"))
	}
	for _, v := range ctx.usedVars() {
		envMap.Set(v[0], v[1])
	}
	body.Set("env", envMap)

	steps := y.S(y.M("uses", checkout, "with", fetchDepth(ph.Always)))
	if !ph.Always {
		for _, a := range g.downloads(m, i, env) {
			steps.Add(a)
		}
		if c := g.cache(m); c != nil {
			steps.Add(c)
		}
	}
	if v := ctx.vaultStep(); v != nil {
		steps.Add(v)
	}
	run := y.M("shell", "sh", "run", y.Literal(strings.Join(script, "\n")+"\n"))
	if ph.Always {
		run = y.M("id", "o3", "shell", "sh", "run", y.Literal(strings.Join(script, "\n")+"\n"))
	}
	steps.Add(run)
	if len(ph.Produces) > 0 {
		steps.Add(y.M("run", "touch \""+keepFile+"\"", "shell", "sh"))
		steps.Add(y.M("uses", uploadAction, "with", y.M(
			"name", artifactName(m, ph, env),
			"path", y.Literal(strings.Join(append([]string{keepFile}, ph.Produces...), "\n")+"\n"),
			"retention-days", 1,
			"include-hidden-files", true,
		)))
	}
	body.Set("steps", steps)
}

func fetchDepth(full bool) *y.Map {
	if full {
		return y.M("fetch-depth", 0) // the version suffix needs the last commit touching the module
	}
	return nil
}

// downloads restores the files of earlier producing phases, and consumed files of other modules.
func (g *gen) downloads(m *model.Module, i int, env *model.Environment) []*y.Map {
	var out []*y.Map
	for k := 0; k < i; k++ {
		q := m.Phases[k]
		if q.Always || len(q.Produces) == 0 || (q.PerEnvironment && env == nil) {
			continue
		}
		var qe *model.Environment
		if q.PerEnvironment {
			qe = env
		}
		out = append(out, y.M("uses", downAction, "with", y.M("name", artifactName(m, q, qe), "path", ".")))
	}
	if !m.Phases[i].PerEnvironment {
		for _, c := range m.Consumes {
			src := g.p.Module(c.From)
			ph := src.Phase(c.Phase)
			// Absent when the producer did not run: O3_SOURCE_MODE then falls back to the registry.
			out = append(out, y.M("uses", downAction, "continue-on-error", true,
				"with", y.M("name", artifactName(src, ph, nil), "path", ".")))
		}
	}
	return out
}

func (g *gen) cache(m *model.Module) *y.Map {
	if len(m.Cache.Paths) == 0 {
		return nil
	}
	key := "o3-" + m.Name + "-${{ runner.os }}"
	if len(m.Cache.Key) > 0 {
		var quoted []string
		for _, k := range m.Cache.Key {
			quoted = append(quoted, "'"+k+"'")
		}
		key += "-${{ hashFiles(" + strings.Join(quoted, ", ") + ") }}"
	}
	return y.M("uses", cacheAction, "with", y.M(
		"path", y.Literal(strings.Join(m.Cache.Paths, "\n")+"\n"),
		"key", key,
		"restore-keys", "o3-"+m.Name+"-${{ runner.os }}-",
	))
}

func (g *gen) usesVault(m *model.Module) bool {
	check := func(v model.Value) bool {
		for _, r := range v.Refs() {
			if r.Kind == placeholder.KindSecret && g.p.SecretSourceType(r.Source) == "vault" {
				return true
			}
		}
		return false
	}
	for _, e := range m.Env {
		if check(e.Value) {
			return true
		}
	}
	for _, r := range append(append([]model.RegistryUse{}, m.Publish...), m.Pull...) {
		for _, a := range r.Auth {
			if check(a.Value) {
				return true
			}
		}
	}
	return false
}

// --- values ---

// values renders references for one job and records the variables they need.
type values struct {
	g     *gen
	m     *model.Module
	entry bool // promotion job in the entry workflow: values come from needs, not inputs
	boot  bool // bootstrap run: an output is the image another bootstrapped module pushed
	vars  map[string]string
	vault map[string]placeholder.Ref
}

func mustValue(s string) model.Value {
	v, err := model.NewValue(s)
	if err != nil {
		panic(err)
	}
	return v
}

func (c *values) versioning() string {
	if c.entry {
		return "${{ needs." + changesJob + ".outputs.versioning }}"
	}
	return "${{ inputs.versioning }}"
}

// own is an output of the module's own version job.
func (c *values) own(output string) string {
	if c.entry {
		return "${{ needs." + callerID(c.m.Name) + ".outputs." + output + " }}"
	}
	return "${{ needs." + versionJobID + ".outputs." + output + " }}"
}

func (c *values) setVar(name, expr string) {
	if c.vars == nil {
		c.vars = map[string]string{}
	}
	c.vars[name] = expr
}

func (c *values) usedVars() [][2]string {
	var out [][2]string
	for _, k := range sortedKeys(c.vars) {
		out = append(out, [2]string{k, c.vars[k]})
	}
	return out
}

func (c *values) outputVar(owner, output string) string {
	name := model.OutputVar(owner, output)
	switch {
	case owner == c.m.Name:
		c.setVar(name, c.own(output))
	case c.entry:
		c.setVar(name, "${{ needs."+callerID(owner)+".outputs."+output+" }}")
	default:
		c.setVar(name, "${{ inputs."+name+" }}")
	}
	return name
}

func (c *values) export(name string, v model.Value) string {
	return "export " + name + `="` + v.Render(c.ref(true)) + `"`
}

func (c *values) ref(quoted bool) func(placeholder.Ref) string {
	lit := func(t string) string {
		if quoted {
			t = backend.ShellQuote(t)
		}
		return strings.ReplaceAll(t, "${{", "${{ '${{' }}")
	}
	return func(r placeholder.Ref) string {
		switch r.Kind {
		case placeholder.KindOutput:
			owner := c.g.p.Module(r.Module).Outputs[r.Output]
			if c.boot {
				return lit(backend.BootstrapRef(c.g.p, c.g.p.Module(owner)))
			}
			return "${" + c.outputVar(owner, r.Output) + "}"
		case placeholder.KindSecret:
			return "${" + c.secretVar(r) + "}"
		case placeholder.KindContext:
			if r.Scope == "project" {
				return lit(c.g.p.Project)
			}
			return lit(c.m.Name)
		}
		return ""
	}
}

func (c *values) secretVar(r placeholder.Ref) string {
	name := "O3_SECRET_" + model.EnvName(r.Source) + "_" + model.EnvName(r.Key)
	switch c.g.p.SecretSourceType(r.Source) {
	case "native":
		c.setVar(name, "${{ secrets."+r.Key+" }}")
	case "vault":
		if c.vault == nil {
			c.vault = map[string]placeholder.Ref{}
		}
		c.vault[name] = r
	default:
		c.g.gap(c.m.Name, "secret", fmt.Sprintf("secret source %q of type %s is not generated in V1: provide %s yourself", r.Source, c.g.p.SecretSourceType(r.Source), name))
	}
	return name
}

// vaultStep reads Vault secrets with GitHub OIDC (hashicorp/vault-action exports them as env vars).
func (c *values) vaultStep() *y.Map {
	if len(c.vault) == 0 {
		return nil
	}
	var sources []string
	for _, r := range c.vault {
		if !slices.Contains(sources, r.Source) {
			sources = append(sources, r.Source)
		}
	}
	sort.Strings(sources)
	if len(sources) > 1 {
		c.g.gap(c.m.Name, "secret", fmt.Sprintf("several Vault sources %v in one job: only %s is read", sources, sources[0]))
	}
	src := c.g.p.SecretSource(sources[0])
	mount := src.Params["mount"]
	if mount == "" {
		mount = "secret"
	}
	var lines []string
	for _, name := range sortedKeys(c.vault) {
		r := c.vault[name]
		if r.Source != sources[0] {
			continue
		}
		p, field, _ := strings.Cut(r.Key, "#")
		if field == "" {
			p, field = path.Dir(p), path.Base(p)
		}
		lines = append(lines, mount+"/data/"+p+" "+field+" | "+name+" ;")
	}
	with := y.M("url", src.Params["url"], "method", "jwt", "role", src.Params["role"])
	if src.Params["authPath"] != "" {
		with.Set("path", src.Params["authPath"])
	}
	with.Set("secrets", y.Literal(strings.Join(lines, "\n")+"\n"))
	return y.M("uses", vaultAction, "with", with)
}

func (c *values) consumes() []string {
	var out []string
	single := len(c.m.Consumes) == 1
	for _, cs := range c.m.Consumes {
		src := c.g.p.Module(cs.From)
		dir := path.Join(src.Path, staticDir(cs.Files[0]))
		pre := `O3_SOURCE_` + model.EnvName(cs.From) + `_`
		set := func(k, v string) { out = append(out, `export `+pre+k+`="`+v+`"`) }
		set("MODULE", cs.From)
		set("VERSION", "${"+c.outputVar(cs.From, "version")+"}")
		set("DIR", dir)
		if owner, ok := src.Outputs["artifact"]; ok {
			set("ARTIFACT", "${"+c.outputVar(owner, "artifact")+"}")
		}
		if len(src.Publish) > 0 {
			set("REGISTRY_ID", src.Publish[0].ID)
			set("REGISTRY_URL", backend.ShellQuote(src.Publish[0].URL))
			set("REGISTRY_TYPE", src.Publish[0].Type)
		}
		out = append(out, fmt.Sprintf(`if [ -n "$(ls -A "$GITHUB_WORKSPACE/%s" 2>/dev/null)" ]; then export %sMODE=local; else export %sMODE=registry; fi`, dir, pre, pre))
		if single {
			for _, k := range []string{"MODULE", "VERSION", "DIR", "ARTIFACT", "REGISTRY_ID", "REGISTRY_URL", "REGISTRY_TYPE", "MODE"} {
				out = append(out, `export O3_SOURCE_`+k+`="${`+pre+k+`:-}"`)
			}
		}
	}
	return out
}

func staticDir(pattern string) string {
	segs := strings.Split(pattern, "/")
	var parts []string
	for _, seg := range segs {
		if strings.ContainsAny(seg, "*?[") {
			break
		}
		parts = append(parts, seg)
	}
	if len(parts) == len(segs) {
		parts = parts[:len(parts)-1]
	}
	return strings.Join(parts, "/")
}

// --- report items ---

func (g *gen) todos() {
	add := func(s string) { g.res.Todos = append(g.res.Todos, backend.Todo{Target: "github", What: s}) }
	add("Allow GitHub Actions to push the branch o3/previous (o3-advance uses GITHUB_TOKEN with contents: write): do not protect it, or let github-actions[bot] bypass the rule.")
	for _, e := range g.p.Environments {
		promoted := false
		for _, b := range g.p.Branches {
			for _, er := range backend.ApplyEnvs(g.p, b) {
				promoted = promoted || (er.Env.Name == e.Name && er.Manual)
			}
		}
		if promoted {
			add(fmt.Sprintf("Create the environment %q with required reviewers: GitHub has no manual job, the review is the promotion gate.", e.Name))
		}
	}
	add("Images run as job containers: JavaScript actions (checkout, cache, artifacts) run there with GitHub's own node: the image needs glibc, libstdc++ and git (the catalogue images are Wolfi-based and have them).")
	if boot := g.p.Bootstrapped(); len(boot) > 0 {
		var refs []string
		for _, m := range boot {
			refs = append(refs, backend.BootstrapRef(g.p, m))
		}
		add("Before the first pipeline (and to repair a broken image), run the workflow \"o3 · bootstrap\" from the Actions tab: it builds and pushes " + strings.Join(refs, ", ") + ".")
	}
	add("To run chosen modules by hand, run the workflow \"o3\" with the input modules (comma-separated): what depends on them runs too, o3/previous does not move.")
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
		add("Create the repository secrets: " + strings.Join(slices.Compact(native), ", ") + " (not available to pull requests from forks).")
	}
	if vault {
		add("Configure Vault's JWT auth to trust GitHub OIDC (https://token.actions.githubusercontent.com) for the roles in o3.yaml.")
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
