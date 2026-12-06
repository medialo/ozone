// Package placeholder parses the ${...} references used in o3.yaml values.
//
// Supported forms:
//
//	${<module>.<output>}         value produced by another module (exact, resolved by o3)
//	${secret:<source>:<key>}     secret fetched from a declared secret source
//	${project.name}              descriptor-level context
//	${module.name}               name of the module the value belongs to
//
// "$${" escapes a literal "${".
package placeholder

import (
	"fmt"
	"strings"
)

// Kind classifies a reference.
type Kind int

const (
	KindOutput  Kind = iota // ${api.version}
	KindSecret              // ${secret:vault:db/api#password}
	KindContext             // ${project.name}, ${module.name}
)

// Ref is one parsed reference.
type Ref struct {
	Kind   Kind
	Raw    string // text between ${ and }
	Module string // KindOutput: producing module
	Output string // KindOutput: output key
	Source string // KindSecret: secret source id
	Key    string // KindSecret: key within the source
	Scope  string // KindContext: "project" or "module"
	Field  string // KindContext: field name
}

// Reserved module names, because they are context scopes.
var Reserved = map[string]bool{"project": true, "module": true, "secret": true}

// Segment is either literal text or a reference.
type Segment struct {
	Text string
	Ref  *Ref
}

// Parse splits s into literal text and references.
func Parse(s string) ([]Segment, error) {
	var segs []Segment
	var lit strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "$${") {
			lit.WriteString("${")
			i += 3
			continue
		}
		if strings.HasPrefix(s[i:], "${") {
			end := strings.IndexByte(s[i+2:], '}')
			if end < 0 {
				return nil, fmt.Errorf("unterminated reference starting at %q", s[i:])
			}
			raw := s[i+2 : i+2+end]
			ref, err := parseRef(raw)
			if err != nil {
				return nil, err
			}
			if lit.Len() > 0 {
				segs = append(segs, Segment{Text: lit.String()})
				lit.Reset()
			}
			segs = append(segs, Segment{Ref: ref})
			i += 2 + end + 1
			continue
		}
		lit.WriteByte(s[i])
		i++
	}
	if lit.Len() > 0 {
		segs = append(segs, Segment{Text: lit.String()})
	}
	return segs, nil
}

// Refs returns only the references found in s.
func Refs(s string) ([]Ref, error) {
	segs, err := Parse(s)
	if err != nil {
		return nil, err
	}
	var out []Ref
	for _, sg := range segs {
		if sg.Ref != nil {
			out = append(out, *sg.Ref)
		}
	}
	return out, nil
}

func parseRef(raw string) (*Ref, error) {
	if raw == "" {
		return nil, fmt.Errorf("empty reference ${}")
	}
	if rest, ok := strings.CutPrefix(raw, "secret:"); ok {
		source, key, found := strings.Cut(rest, ":")
		if !found || source == "" || key == "" {
			return nil, fmt.Errorf("invalid secret reference ${%s}: expected ${secret:<source>:<key>}", raw)
		}
		return &Ref{Kind: KindSecret, Raw: raw, Source: source, Key: key}, nil
	}
	head, tail, found := strings.Cut(raw, ".")
	if !found || head == "" || tail == "" || strings.Contains(tail, ".") {
		return nil, fmt.Errorf("invalid reference ${%s}: expected ${<module>.<output>}", raw)
	}
	if head == "project" || head == "module" {
		if tail != "name" {
			return nil, fmt.Errorf("unknown context reference ${%s}: only ${%s.name} is supported", raw, head)
		}
		return &Ref{Kind: KindContext, Raw: raw, Scope: head, Field: tail}, nil
	}
	return &Ref{Kind: KindOutput, Raw: raw, Module: head, Output: tail}, nil
}

// Render rebuilds the string, replacing each reference with resolve(ref).
// Literal text is emitted unescaped: escaping for a given CI syntax is the backend's job.
func Render(segs []Segment, resolve func(Ref) string) string {
	var b strings.Builder
	for _, sg := range segs {
		if sg.Ref != nil {
			b.WriteString(resolve(*sg.Ref))
		} else {
			b.WriteString(sg.Text)
		}
	}
	return b.String()
}
