package placeholder

import "testing"

func TestParse(t *testing.T) {
	refs, err := Refs("img=${api.image} pw=${secret:vault:db/api#password} p=${project.name} $${literal}")
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 3 {
		t.Fatalf("refs = %+v", refs)
	}
	if r := refs[0]; r.Kind != KindOutput || r.Module != "api" || r.Output != "image" {
		t.Fatalf("output ref = %+v", r)
	}
	if r := refs[1]; r.Kind != KindSecret || r.Source != "vault" || r.Key != "db/api#password" {
		t.Fatalf("secret ref = %+v", r)
	}
	if r := refs[2]; r.Kind != KindContext || r.Scope != "project" {
		t.Fatalf("context ref = %+v", r)
	}
	segs, _ := Parse("a ${x.y} $${z}")
	if got := Render(segs, func(Ref) string { return "V" }); got != "a V ${z}" {
		t.Fatalf("render = %q", got)
	}
}

func TestParseErrors(t *testing.T) {
	for _, s := range []string{"${}", "${api}", "${a.b.c}", "${secret:vault}", "${project.id}", "${api.version"} {
		if _, err := Refs(s); err == nil {
			t.Errorf("%q: expected an error", s)
		}
	}
}
