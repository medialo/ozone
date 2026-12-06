package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"o3/internal/descriptor"
)

func TestResolveWithDefaults(t *testing.T) {
	c, err := Official()
	if err != nil {
		t.Fatal(err)
	}
	e, full, err := c.Resolve(descriptor.Tech{Lang: "java"})
	if err != nil {
		t.Fatal(err)
	}
	if full.Tool != "maven" || full.Version != "21" || e.Image != "o3hub/java-maven:21" {
		t.Fatalf("resolved %+v -> %s", full, e.Image)
	}
	if _, _, err := c.Resolve(descriptor.Tech{Lang: "java", Version: "17"}); err == nil ||
		!strings.Contains(err.Error(), "available for java: java/maven@21") {
		t.Fatalf("expected a suggestion, got %v", err)
	}
}

func TestUserLayerReplacesWholeEntry(t *testing.T) {
	c, _ := Official()
	p := filepath.Join(t.TempDir(), "acme.yaml")
	os.WriteFile(p, []byte(`
entries:
  - match: { lang: java, tool: maven, version: "21" }
    image: acme/java-maven-oracle:21
    phases:
      - { name: version, outputs: [version] }
      - { name: build }
      - { name: test }
      - { name: sonar, image: sonarsource/sonar-scanner-cli, steps: [{ run: sonar-scanner }] }
`), 0o644)
	if err := c.AddFile(p); err != nil {
		t.Fatal(err)
	}
	e, _, err := c.Resolve(descriptor.Tech{Lang: "java"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Image != "acme/java-maven-oracle:21" || len(e.Phases) != 4 || e.Containerize != nil || len(e.Env) != 0 {
		t.Fatalf("entry not replaced as a whole: %+v", e)
	}
	if len(c.Sources) != 2 {
		t.Fatalf("sources = %v", c.Sources)
	}
}
