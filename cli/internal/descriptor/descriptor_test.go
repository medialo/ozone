package descriptor

import (
	"strings"
	"testing"
)

func TestLoadSample(t *testing.T) {
	d, err := Load("../../../testdata/monorepo-sample/o3.yaml")
	if err != nil {
		t.Fatalf("sample should be valid: %v", err)
	}
	if got := d.ModuleNames(); strings.Join(got, ",") != "api,infra,lib,web" {
		t.Fatalf("modules = %v", got)
	}
	if d.Branches["main"].Versioning != "suffix" || d.Branches["release/*"].Versioning != "strict" {
		t.Fatalf("branches = %+v", d.Branches)
	}
}

func TestDiagnostics(t *testing.T) {
	cases := []struct {
		name, yaml, want string
	}{
		{"unknown field", "project: {name: x}\ntargets: [github]\nmodules:\n  a: {path: a, tech: {lang: go}, bogus: 1}\n", "o3.yaml:4: field bogus not found"},
		{"missing path", "project: {name: x}\ntargets: [github]\nmodules:\n  a:\n    tech: {lang: go}\n", ":4: modules.a.path: is required"},
		{"bad target", "project: {name: x}\ntargets: [jenkins]\nmodules:\n  a: {path: a, tech: {lang: go}}\n", `unknown target "jenkins"`},
		{"unknown dep", "project: {name: x}\ntargets: [github]\nmodules:\n  api: {path: a, tech: {lang: go}}\n  web: {path: w, tech: {lang: go}, dependsOn: [apu]}\n", `unknown module "apu" (did you mean "api"?)`},
		{"unknown secret source", "project: {name: x}\ntargets: [github]\nmodules:\n  a: {path: a, tech: {lang: go}, env: {T: \"${secret:vlt:x}\"}}\n", `unknown secret source "vlt"`},
		{"own output", "project: {name: x}\ntargets: [github]\nmodules:\n  a: {path: a, tech: {lang: go}, env: {V: \"${a.version}\"}}\n", "cannot reference its own output"},
		{"path escape", "project: {name: x}\ntargets: [github]\nmodules:\n  a: {path: ../other, tech: {lang: go}}\n", "relative to the repository root"},
		{"add without after", "project: {name: x}\ntargets: [github]\nmodules:\n  a: {path: a, tech: {lang: go}, add: [{name: e2e}]}\n", "after: is required"},
		{"unknown env in branch", "project: {name: x}\ntargets: [github]\nbranches: {main: {deploy: [dev]}}\nmodules:\n  a: {path: a, tech: {lang: go}}\n", `unknown environment "dev"`},
		{"reserved name", "project: {name: x}\ntargets: [github]\nmodules:\n  project: {path: a, tech: {lang: go}}\n", "reserved name"},
		{"bootstrap without tags", "project: {name: x}\ntargets: [github]\nmodules:\n  a: {path: a, tech: {lang: docker}, bootstrap: {}}\n", "bootstrap.tags: at least one tag is required"},
		{"bootstrap bad tag", "project: {name: x}\ntargets: [github]\nmodules:\n  a: {path: a, tech: {lang: docker}, bootstrap: {tags: [\"1+x\"]}}\n", `"1+x" is not a valid docker tag`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml), "o3.yaml")
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}
