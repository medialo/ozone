package gitlab

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"o3/internal/backend"
	"o3/internal/config"
	"o3/internal/deliver"
	"o3/internal/limits"
	"o3/internal/model"
	"o3/internal/planner"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const (
	sample = "../../../../testdata/monorepo-sample/o3.yaml"
	golden = "../../../../testdata/golden/gitlab"
)

func samplePlan(t *testing.T) *model.Plan {
	t.Helper()
	r, err := config.Load(config.Options{Descriptor: sample, NoGlobal: true, Targets: []string{"gitlab"}})
	if err != nil {
		t.Fatal(err)
	}
	// Fixed sources: golden files must not change when the sample's bytes change.
	p, err := planner.Build(r.Descriptor, r.Catalog, []string{"test"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBootstrapAndForcedModules(t *testing.T) {
	r, err := config.Load(config.Options{Descriptor: "../../../../testdata/bootstrap-sample/o3.yaml", NoGlobal: true, Targets: []string{"gitlab"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := planner.Build(r.Descriptor, r.Catalog, []string{"test"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Backend{}.Render(p, profile(t, limits.Overrides{}))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range res.Files {
		files[f.Path] = string(f.Content)
	}
	entry := files[".gitlab-ci.yml"]
	for _, want := range []string{
		"o3:bootstrap:",
		"image: docker:27-cli",
		`- if: $O3_BOOTSTRAP == "true"`,
		`export BASE_IMAGE="docker.io/demo/demo-base:1"`,
		`printf '%s' "$O3_REGISTRY_HUB_TOKEN" | docker login "docker.io" -u "$O3_REGISTRY_HUB_USER" --password-stdin`,
		`docker push "docker.io/demo/demo-base:1"`,
		"O3_MODULES:",
	} {
		if !strings.Contains(entry, want) {
			t.Errorf(".gitlab-ci.yml lacks %q", want)
		}
	}
	// tool runs when base or tool is forced; app only when app is.
	tool, app := files[".o3/gitlab/tool.yml"], files[".o3/gitlab/app.yml"]
	if !strings.Contains(tool, `$O3_MODULES =~ /(^|,) *(base|tool) *(,|$)/`) {
		t.Errorf("tool jobs do not run when base is forced:\n%s", tool)
	}
	if !strings.Contains(app, `$O3_MODULES =~ /(^|,) *(app) *(,|$)/`) {
		t.Errorf("app jobs: wrong forced rule")
	}
	if strings.Count(tool, `if: $O3_BOOTSTRAP == "true"`) != strings.Count(tool, "rules:") {
		t.Error("every job must stay out of the bootstrap pipeline")
	}
}

func profile(t *testing.T, o limits.Overrides) limits.Profile {
	l, err := limits.For("gitlab", "", o)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestGolden(t *testing.T) {
	p := samplePlan(t)
	res, err := Backend{}.Render(p, profile(t, limits.Overrides{}))
	if err != nil {
		t.Fatal(err)
	}
	files := deliver.Files(p, []*backend.Result{res})
	if *update {
		os.RemoveAll(golden)
		if err := deliver.Write(golden, files); err != nil {
			t.Fatal(err)
		}
		return
	}
	if stale := deliver.Check(golden, files); len(stale) > 0 {
		t.Fatalf("generated files differ from %s (run go test ./internal/backend/gitlab -update to accept): %v", golden, stale)
	}
	var count int
	filepath.WalkDir(golden, func(_ string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			count++
		}
		return nil
	})
	if count != len(files) {
		t.Fatalf("golden has %d files, generated %d", count, len(files))
	}
}

func TestContent(t *testing.T) {
	p := samplePlan(t)
	res, err := Backend{}.Render(p, profile(t, limits.Overrides{}))
	if err != nil {
		t.Fatal(err)
	}
	get := func(name string) string {
		for _, f := range res.Files {
			if f.Path == name {
				return string(f.Content)
			}
		}
		t.Fatalf("no file %s", name)
		return ""
	}
	infra := get(".o3/gitlab/infra.yml")
	for _, want := range []string{
		`export API_IMAGE="${O3_API_CONTAINER_IMAGE}"`, // promoted output, exact value via dotenv
		"compare_to: refs/heads/o3/previous",
		"allow_failure: true", // promotions never block o3:advance
	} {
		if !strings.Contains(infra, want) {
			t.Errorf("infra.yml lacks %q", want)
		}
	}
	// prod: project LOG_LEVEL then the environment's, so the environment wins.
	prod := infra[strings.Index(infra, "infra:apply:prod:"):]
	if i, j := strings.Index(prod, `LOG_LEVEL="info"`), strings.Index(prod, `LOG_LEVEL="warn"`); i < 0 || j < i {
		t.Errorf("environment variables must be exported after project ones")
	}
	// apply:dev is not generated on release branches (they deploy from staging).
	dev := infra[strings.Index(infra, "infra:apply:dev:"):strings.Index(infra, "infra:apply:staging:")]
	if strings.Contains(dev, "release") {
		t.Errorf("apply:dev must not run on release branches")
	}
	api := get(".o3/gitlab/api.yml")
	if strings.Contains(api, "api:publish") {
		t.Errorf("api has no registry: no publish job")
	}
	if !strings.Contains(api, "id_tokens") || !strings.Contains(api, "vault: db/api/password@secret") {
		t.Errorf("vault secret not rendered with the native integration")
	}
}

func TestIncludeBudgetGroupsModules(t *testing.T) {
	p := samplePlan(t)
	two := 2
	res, err := Backend{}.Render(p, profile(t, limits.Overrides{MaxIncludes: &two}))
	if err != nil {
		t.Fatal(err)
	}
	var modules int
	for _, f := range res.Files {
		if strings.HasPrefix(f.Path, ".o3/gitlab/") {
			modules++
			if !strings.Contains(f.Path, "group-") {
				t.Errorf("expected grouped files, got %s", f.Path)
			}
		}
	}
	if modules != 2 {
		t.Fatalf("expected 2 grouped files, got %d", modules)
	}
}

func TestJobBudgetFails(t *testing.T) {
	ten := 10
	_, err := Backend{}.Render(samplePlan(t), profile(t, limits.Overrides{MaxJobs: &ten}))
	var be *backend.BudgetError
	if !errors.As(err, &be) || !strings.Contains(err.Error(), "max 10") || !strings.Contains(err.Error(), "infra=8") {
		t.Fatalf("expected a budget error with the per-module count, got %v", err)
	}
}

func TestReport(t *testing.T) {
	p := samplePlan(t)
	res, _ := Backend{}.Render(p, profile(t, limits.Overrides{}))
	report := string(deliver.Report(p, []*backend.Result{res}))
	for _, want := range []string{"O3_PUSH_TOKEN", "rev-list --max-parents=0", `Protect the environment "prod"`, "DOCKERHUB_TOKEN", "privileged"} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q", want)
		}
	}
}
