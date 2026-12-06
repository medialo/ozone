package github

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
	golden = "../../../../testdata/golden/github"
)

func samplePlan(t *testing.T) *model.Plan {
	t.Helper()
	r, err := config.Load(config.Options{Descriptor: sample, NoGlobal: true, Targets: []string{"github"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := planner.Build(r.Descriptor, r.Catalog, []string{"test"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func renderFile(t *testing.T, descriptor string) *backend.Result {
	t.Helper()
	r, err := config.Load(config.Options{Descriptor: descriptor, NoGlobal: true, Targets: []string{"github"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := planner.Build(r.Descriptor, r.Catalog, []string{"test"})
	if err != nil {
		t.Fatal(err)
	}
	l, _ := limits.For("github", "", limits.Overrides{})
	res, err := Backend{}.Render(p, l)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func file(t *testing.T, res *backend.Result, path string) string {
	t.Helper()
	for _, f := range res.Files {
		if f.Path == path {
			return string(f.Content)
		}
	}
	t.Fatalf("%s not generated", path)
	return ""
}

func TestBootstrap(t *testing.T) {
	res := renderFile(t, "../../../../testdata/bootstrap-sample/o3.yaml")
	boot := file(t, res, ".github/workflows/o3-bootstrap.yml")
	for _, want := range []string{
		"on: workflow_dispatch",
		"HUB_TOKEN: ${{ secrets.HUB_TOKEN }}",
		`docker login "docker.io" -u "$O3_REGISTRY_HUB_USER" --password-stdin`,
		// tool is built FROM the base image the same run has just built
		`export BASE_IMAGE="docker.io/demo/demo-base:1"`,
		`docker build -f "images/tool/Dockerfile" --build-arg O3_PROJECT --build-arg O3_MODULE --build-arg O3_VERSION --build-arg BASE_IMAGE -t "docker.io/demo/tool:2" -t "docker.io/demo/tool:latest" .`,
		`docker push "docker.io/demo/tool:latest"`,
	} {
		if !strings.Contains(boot, want) {
			t.Errorf("bootstrap workflow lacks %q", want)
		}
	}
	if strings.Contains(boot, "container:") {
		t.Error("the bootstrap job must run on the runner, not in an o3 image")
	}
	if strings.Index(boot, "bootstrap base") > strings.Index(boot, "bootstrap tool") {
		t.Error("base must be built before tool, which is FROM it")
	}

	entry := file(t, res, ".github/workflows/o3.yml")
	for _, want := range []string{
		"MODULES: ${{ inputs.modules }}",
		`tool) changed+="images/tool"$'\n' ;;`,
		`*) echo "o3: unknown module '$name' (modules: app, base, tool)"; exit 1 ;;`,
		"&& !inputs.modules",
	} {
		if !strings.Contains(entry, want) {
			t.Errorf("entry workflow lacks %q", want)
		}
	}
}

func TestNoBootstrapWorkflowWithoutBootstrap(t *testing.T) {
	_, res, err := render(t, limits.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Files {
		if strings.HasSuffix(f.Path, "o3-bootstrap.yml") {
			t.Fatal("bootstrap workflow generated without bootstrapped modules")
		}
	}
}

func render(t *testing.T, o limits.Overrides) (*model.Plan, *backend.Result, error) {
	t.Helper()
	p := samplePlan(t)
	l, err := limits.For("github", "", o)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Backend{}.Render(p, l)
	return p, res, err
}

func TestGolden(t *testing.T) {
	p, res, err := render(t, limits.Overrides{})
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
		t.Fatalf("generated files differ from %s (run go test ./internal/backend/github -update to accept): %v", golden, stale)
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
	_, res, err := render(t, limits.Overrides{})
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
	entry := get(".github/workflows/o3.yml")
	for _, want := range []string{
		"O3_API_CONTAINER_IMAGE: ${{ needs.api-container.outputs.image }}", // promoted output passed to infra
		"infra-apply-prod:",          // promotions live in the entry workflow
		"environment: prod",          //   guarded by the environment's reviewers
		"!cancelled() && !failure()", //   and not skipped when the previous environment was automatic
		"o3/previous is missing or not an ancestor: full build", // decision Q58
	} {
		if !strings.Contains(entry, want) {
			t.Errorf("o3.yml lacks %q", want)
		}
	}
	advance := entry[strings.Index(entry, "  o3-advance:"):]
	if strings.Contains(advance, "infra-apply") {
		t.Errorf("o3-advance must not wait for promotions")
	}
	infra := get(".github/workflows/o3--infra.yml")
	if strings.Contains(infra, "apply-staging:") || strings.Contains(infra, "apply-prod:") {
		t.Errorf("promotions must not be in the module workflow")
	}
	if !strings.Contains(infra, "apply-dev:") || !strings.Contains(infra, "plan-prod:") {
		t.Errorf("automatic deployment and every plan belong to the module workflow")
	}
	api := get(".github/workflows/o3--api.yml")
	if !strings.Contains(api, "hashicorp/vault-action") || !strings.Contains(api, "secret/data/db/api password | O3_SECRET_VAULT_DB_API_PASSWORD") {
		t.Errorf("vault secret not read with OIDC")
	}
	container := get(".github/workflows/o3--api-container.yml")
	if !strings.Contains(container, "continue-on-error: true") || !strings.Contains(container, "name: o3-api-build") {
		t.Errorf("consumed files must be downloaded, tolerating a producer that did not run")
	}
}

func TestReusableWorkflowBudget(t *testing.T) {
	three := 3
	_, _, err := render(t, limits.Overrides{MaxReusableWorkflows: &three})
	var be *backend.BudgetError
	if !errors.As(err, &be) || !strings.Contains(err.Error(), "max 3") {
		t.Fatalf("expected a budget error, got %v", err)
	}
}
