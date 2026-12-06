package planner

import (
	"slices"
	"strings"
	"testing"

	"o3/internal/catalog"
	"o3/internal/descriptor"
	"o3/internal/model"
)

func plan(t *testing.T, yaml string) (*model.Plan, error) {
	t.Helper()
	d, err := descriptor.Parse([]byte(yaml), "o3.yaml")
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	cat, err := catalog.Official()
	if err != nil {
		t.Fatal(err)
	}
	return Build(d, cat, nil)
}

func mustPlan(t *testing.T, yaml string) *model.Plan {
	t.Helper()
	p, err := plan(t, yaml)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSample(t *testing.T) {
	d, err := descriptor.Load("../../../testdata/monorepo-sample/o3.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cat, _ := catalog.Official()
	p, err := Build(d, cat, nil)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, m := range p.Modules {
		order = append(order, m.Name)
	}
	// dependencies first: lib before api, api before its container, container before infra
	pos := func(n string) int { return slices.Index(order, n) }
	if !(pos("lib") < pos("api") && pos("api") < pos("api-container") && pos("api-container") < pos("infra") && pos("api") < pos("web")) {
		t.Fatalf("order = %v", order)
	}
	c := p.Module("api-container")
	if !c.Virtual || c.Version.From != "api" || c.Dockerfile != ".o3/docker/api/Dockerfile" || len(c.GeneratedFiles) != 1 {
		t.Fatalf("virtual container = %+v", c)
	}
	if got := p.Module("api").Outputs["image"]; got != "api-container" {
		t.Fatalf("image output not promoted: %q", got)
	}
	if got := p.Module("infra").Deps; !slices.Equal(got, []string{"api", "api-container"}) {
		t.Fatalf("infra deps = %v", got)
	}
	// lib changes -> api, web, api-container, infra all run: lib's path is in their closure.
	for _, n := range []string{"api", "web", "api-container", "infra"} {
		if !slices.Contains(p.Module(n).Watched, "libs/core") {
			t.Errorf("%s does not watch libs/core: %v", n, p.Module(n).Watched)
		}
	}
	// web changes -> only web: nobody else watches apps/web.
	for _, m := range p.Modules {
		if m.Name != "web" && slices.Contains(m.Watched, "apps/web") {
			t.Errorf("%s watches apps/web", m.Name)
		}
	}
	// prod is protected by policy
	for _, e := range p.Environments {
		if e.Name == "prod" && !e.Approval {
			t.Error("prod must require approval")
		}
	}
	if len(p.Secrets) != 4 {
		t.Errorf("secrets = %+v", p.Secrets)
	}
	// lib 5, api 4 and web 4 (no registry: no publish), api-container 4, infra 2 + plan/apply × 3 environments
	if got := p.JobCount(); got != 5+4+4+4+(2+3+3) {
		t.Errorf("jobs = %d", got)
	}
}

const head = "project: {name: x}\ntargets: [github]\n"

func TestPhaseEditing(t *testing.T) {
	p := mustPlan(t, head+`modules:
  api:
    path: api
    tech: {lang: java}
    skip: [lint]
    add:
      - { name: sonar, after: test, image: sonarsource/sonar-scanner-cli, steps: [{ run: "sonar-scanner -Dsonar.projectKey=${project.name}-${module.name}" }] }
    override:
      - { name: build, steps: [{ run: "mvn -B package -Pci" }], produces: [target/app.jar] }
`)
	var got []string
	for _, ph := range p.Module("api").Phases {
		got = append(got, ph.Name)
	}
	if !slices.Equal(got, []string{"version", "build", "test", "sonar"}) { // no registry: publish dropped
		t.Fatalf("phases = %v", got)
	}
	if b := p.Module("api").Phase("build"); b.Produces[0] != "api/target/app.jar" || b.Image != "o3hub/java-maven:21" {
		t.Fatalf("build = %+v", b)
	}
}

func TestErrors(t *testing.T) {
	cases := []struct{ name, yaml, want string }{
		{"cycle", `modules:
  a: {path: a, tech: {lang: go}, dependsOn: [b]}
  b: {path: b, tech: {lang: go}, dependsOn: [a]}
`, "dependency cycle: a -> b -> a"},
		{"unknown output", `modules:
  api: {path: a, tech: {lang: java}}
  web: {path: w, tech: {lang: ts}, env: {X: "${api.image}"}}
`, `module "api" has no output "image"`},
		{"unknown tech", `modules:
  a: {path: a, tech: {lang: java, version: "8"}}
`, "no catalogue entry for tech java/maven@8"},
		{"required phase", `policies: {requiredPhases: [test]}
modules:
  a: {path: a, tech: {lang: go}, skip: [test]}
`, "forbids skipping \"test\""},
		{"skip version", `modules:
  a: {path: a, tech: {lang: go}, skip: [version]}
`, "version phase cannot be skipped"},
		{"bad after", `modules:
  a: {path: a, tech: {lang: go}, add: [{name: e2e, after: tset}]}
`, `after "tset": no such phase (did you mean "test"?)`},
		{"consume undeclared", `modules:
  api: {path: a, tech: {lang: java}}
  img: {path: i, tech: {lang: docker}, consumes: [{from: api, phase: build, files: [target/classes/x]}]}
`, "is not declared in the produces of api/build"},
		{"protocol", `registries: {hub: {type: docker, url: docker.io/x}}
modules:
  api: {path: a, tech: {lang: java}, publish: {to: [hub]}}
`, "publishes only [maven]"},
		{"allowed registries", `policies: {allowedRegistries: [registry.acme.io]}
modules:
  a: {path: a, tech: {lang: go}}
`, `image "o3hub/go:1.27" is not in policies.allowedRegistries`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := plan(t, head+tc.yaml)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v does not contain %q", err, tc.want)
			}
		})
	}
}

func TestProducerWithoutRegistryIsForced(t *testing.T) {
	p := mustPlan(t, head+`registries: {hub: {type: docker, url: docker.io/x}, art: {type: maven, url: https://a}}
modules:
  api: {path: api, tech: {lang: java}}
  img: {path: img, tech: {lang: docker}, consumes: [{from: api, phase: build, files: [target/*.jar]}]}
  api2: {path: api2, tech: {lang: java}, publish: {to: [art]}}
  img2: {path: img2, tech: {lang: docker}, consumes: [{from: api2, phase: build, files: [target/*.jar]}]}
`)
	if !slices.Contains(p.Module("api").Watched, "img") {
		t.Errorf("api has no registry: it must run when img changes, watched = %v", p.Module("api").Watched)
	}
	if slices.Contains(p.Module("api2").Watched, "img2") {
		t.Errorf("api2 publishes: img2 fetches from the registry, watched = %v", p.Module("api2").Watched)
	}
}
