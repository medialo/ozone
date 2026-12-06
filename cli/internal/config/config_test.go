package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const sample = "../../../testdata/monorepo-sample/o3.yaml"

func TestLoadSample(t *testing.T) {
	r, err := Load(Options{Descriptor: sample, NoGlobal: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Limits["gitlab"].MaxJobs != 500 || r.Limits["gitlab"].MaxDotenvVars != 20 || r.Limits["github"].MaxReusableWorkflows != 50 {
		t.Fatalf("limits = %+v", r.Limits)
	}
	if len(r.Sources) < 2 {
		t.Fatalf("sources = %v", r.Sources)
	}
}

func TestOrgLayer(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "org.yaml")
	os.WriteFile(cfg, []byte(`
registries:
  nexus: { type: npm, url: https://nexus.acme.io }
policies:
  requiredPhases: [lint]
  allowedRegistries: [docker.io/o3hub, registry.acme.io]
targets:
  gitlab: { limits: gitlab-self-managed-default, overrides: { maxIncludes: 300 } }
`), 0o644)
	r, err := Load(Options{Descriptor: sample, Local: cfg, NoGlobal: true, Targets: []string{"gitlab"}})
	if err != nil {
		t.Fatal(err)
	}
	d := r.Descriptor
	if _, ok := d.Registries["nexus"]; !ok {
		t.Fatal("org registry not merged")
	}
	if !slices.Equal(d.Policies.RequiredPhases, []string{"lint", "test"}) {
		t.Fatalf("policies not hardened: %v", d.Policies.RequiredPhases)
	}
	if p := r.Limits["gitlab"]; p.Name != "gitlab-self-managed-default" || p.MaxIncludes != 300 || p.MaxJobs != 0 {
		t.Fatalf("limits = %+v", p)
	}
	if _, ok := r.Limits["github"]; ok || len(d.Targets) != 1 {
		t.Fatal("--target override ignored")
	}
}

func TestHardenAllowedRegistriesOnlyShrinks(t *testing.T) {
	got := harden(
		policies([]string{"docker.io/o3hub", "registry.acme.io"}),
		policies([]string{"registry.acme.io", "ghcr.io/evil"}),
	).AllowedRegistries
	if !slices.Equal(got, []string{"registry.acme.io"}) {
		t.Fatalf("got %v", got)
	}
}
