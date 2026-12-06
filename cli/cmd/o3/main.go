// Command o3 generates CI pipelines from an o3.yaml monorepo descriptor.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"o3/internal/backend"
	"o3/internal/backend/github"
	"o3/internal/backend/gitlab"
	"o3/internal/config"
	"o3/internal/deliver"
	"o3/internal/model"
	"o3/internal/planner"
)

const usage = `usage: o3 <command> [flags]

commands:
  validate   check o3.yaml with every config layer
  plan       show the resolved modules, phases and jobs
  generate   write the CI files (not yet implemented)

flags:
  -f file        descriptor (default o3.yaml)
  -config file   local config layer (default $O3_CONFIG)
  -target list   comma-separated targets, overrides o3.yaml (github,gitlab)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	file := fs.String("f", "o3.yaml", "descriptor")
	local := fs.String("config", "", "local config layer")
	targets := fs.String("target", "", "targets override")
	out := fs.String("o", "", "output root (default: the descriptor's directory)")
	check := fs.Bool("check", false, "fail if the generated files on disk are out of date")
	_ = fs.Parse(args)

	opts := config.Options{Descriptor: *file, Local: *local}
	if *targets != "" {
		opts.Targets = strings.Split(*targets, ",")
	}

	switch cmd {
	case "validate":
		if _, err := load(opts); err != nil {
			die(err)
		}
		fmt.Printf("%s: ok\n", *file)
	case "plan":
		p, err := load(opts)
		if err != nil {
			die(err)
		}
		printPlan(os.Stdout, p)
	case "generate":
		files, err := generate(opts)
		if err != nil {
			die(err)
		}
		root := filepath.Dir(*file)
		if *out != "" {
			root = *out
		}
		if *check {
			if stale := deliver.Check(root, files); len(stale) > 0 {
				die(fmt.Errorf("o3: generated files are out of date, run `o3 generate`:\n  %s", strings.Join(stale, "\n  ")))
			}
			fmt.Println("o3: generated files are up to date")
			return
		}
		if err := deliver.Write(root, files); err != nil {
			die(err)
		}
		for _, f := range files {
			fmt.Println("wrote", filepath.ToSlash(filepath.Join(root, f.Path)))
		}
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func load(o config.Options) (*model.Plan, error) {
	r, err := config.Load(o)
	if err != nil {
		return nil, err
	}
	return planner.Build(r.Descriptor, r.Catalog, r.Sources)
}

var backends = map[string]backend.Backend{
	"gitlab": gitlab.Backend{},
	"github": github.Backend{},
}

func generate(o config.Options) ([]backend.File, error) {
	r, err := config.Load(o)
	if err != nil {
		return nil, err
	}
	p, err := planner.Build(r.Descriptor, r.Catalog, r.Sources)
	if err != nil {
		return nil, err
	}
	var results []*backend.Result
	for _, t := range r.Descriptor.Targets {
		b, ok := backends[t]
		if !ok {
			return nil, fmt.Errorf("target %s: not implemented yet", t)
		}
		res, err := b.Render(p, r.Limits[t])
		if err != nil {
			return nil, err
		}
		results = append(results, res)
	}
	return deliver.Files(p, results), nil
}

func die(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func printPlan(w io.Writer, p *model.Plan) {
	fmt.Fprintf(w, "project %s (previous pointer tracks %s)\n", p.Project, p.MainBranch)
	fmt.Fprintf(w, "every module runs when changed: o3.yaml %s\n\n", strings.Join(p.ProjectWatch, " "))
	for _, m := range p.Modules {
		kind := ""
		if m.Virtual {
			kind = " (virtual, containerize of " + m.Parent + ")"
		}
		fmt.Fprintf(w, "%s%s  [%s]  %s\n", m.Name, kind, m.Tech, m.Path)
		if len(m.Deps) > 0 {
			fmt.Fprintf(w, "  depends on: %s\n", strings.Join(m.Deps, ", "))
		}
		fmt.Fprintf(w, "  runs when changed: %s\n", strings.Join(m.Watched, ", "))
		if m.Version.From != "" {
			fmt.Fprintf(w, "  version from: %s\n", m.Version.From)
		}
		for _, ph := range m.Phases {
			extra := ""
			if ph.PerEnvironment {
				extra = " ×env"
			}
			if ph.Always {
				extra += " (always)"
			}
			if ph.Image != m.Image {
				extra += " image=" + ph.Image
			}
			fmt.Fprintf(w, "  - %s%s\n", ph.Name, extra)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "jobs (worst case, before technical jobs): %d\n", p.JobCount())
	if len(p.Secrets) > 0 {
		fmt.Fprintln(w, "secrets expected:")
		for _, s := range p.Secrets {
			fmt.Fprintf(w, "  %s (%s): %s  used by %s\n", s.Source, s.Type, s.Key, strings.Join(s.UsedBy, ", "))
		}
	}
}
