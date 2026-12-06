package descriptor

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Diagnostic is a validation problem located in the source file.
type Diagnostic struct {
	File    string
	Line    int
	Path    string
	Message string
}

func (d Diagnostic) String() string {
	loc := d.File
	if d.Line > 0 {
		loc += ":" + strconv.Itoa(d.Line)
	}
	if d.Path != "" {
		return fmt.Sprintf("%s: %s: %s", loc, d.Path, d.Message)
	}
	return fmt.Sprintf("%s: %s", loc, d.Message)
}

// Diagnostics is an error carrying every problem found, sorted by line.
type Diagnostics []Diagnostic

func (ds Diagnostics) Error() string {
	lines := make([]string, len(ds))
	for i, d := range ds {
		lines[i] = d.String()
	}
	return strings.Join(lines, "\n")
}

// Load reads, decodes and validates a descriptor file on its own (no config layers).
func Load(path string) (*Descriptor, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data, path)
}

// Read reads and decodes a descriptor file without validating it.
func Read(path string) (*Descriptor, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Decode(data, path)
}

// Parse decodes and validates descriptor bytes on their own (no config layers).
func Parse(data []byte, file string) (*Descriptor, error) {
	d, err := Decode(data, file)
	if err != nil {
		return nil, err
	}
	if ds := Validate(d); len(ds) > 0 {
		return nil, ds
	}
	return d, nil
}

// Decode reads descriptor bytes without validating them: config layers
// (organisation registries, secret sources…) must be merged before Validate.
// Unknown fields are errors.
func Decode(data []byte, file string) (*Descriptor, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, Diagnostics{{File: file, Message: err.Error()}}
	}
	d := &Descriptor{File: file, Lines: map[string]int{}}
	if len(root.Content) > 0 {
		indexLines(root.Content[0], "", d.Lines)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(d); err != nil {
		var te *yaml.TypeError
		if errors.As(err, &te) {
			var ds Diagnostics
			for _, msg := range te.Errors {
				ds = append(ds, diagFromYAML(file, msg))
			}
			return nil, ds
		}
		return nil, Diagnostics{{File: file, Message: err.Error()}}
	}
	d.applyDefaults()
	return d, nil
}

// diagFromYAML turns "line 12: field foo not found in type ..." into a Diagnostic.
func diagFromYAML(file, msg string) Diagnostic {
	if rest, ok := strings.CutPrefix(msg, "line "); ok {
		if num, text, found := strings.Cut(rest, ": "); found {
			if n, err := strconv.Atoi(num); err == nil {
				return Diagnostic{File: file, Line: n, Message: text}
			}
		}
	}
	return Diagnostic{File: file, Message: msg}
}

func indexLines(n *yaml.Node, path string, out map[string]int) {
	if path != "" {
		out[path] = n.Line
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			p := k.Value
			if path != "" {
				p = path + "." + k.Value
			}
			out[p] = k.Line
			indexLines(v, p, out)
			out[p] = k.Line // the key line is the most useful location
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			indexLines(c, path+"["+strconv.Itoa(i)+"]", out)
		}
	}
}

func (d *Descriptor) applyDefaults() {
	if d.Project.MainBranch == "" {
		d.Project.MainBranch = "main"
	}
	if d.Branches == nil {
		d.Branches = map[string]Branch{}
	}
	if _, ok := d.Branches[d.Project.MainBranch]; !ok {
		d.Branches[d.Project.MainBranch] = Branch{}
	}
	for name, b := range d.Branches {
		if b.Versioning == "" {
			b.Versioning = "suffix"
		}
		d.Branches[name] = b
	}
}

// ModuleNames returns module names sorted, for deterministic output.
func (d *Descriptor) ModuleNames() []string {
	names := make([]string, 0, len(d.Modules))
	for n := range d.Modules {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// LineOf returns the best known line for a path, walking up to parents.
func (d *Descriptor) LineOf(path string) int {
	for p := path; p != ""; {
		if l, ok := d.Lines[p]; ok {
			return l
		}
		i := strings.LastIndexAny(p, ".[")
		if i < 0 {
			break
		}
		p = p[:i]
	}
	return 0
}
