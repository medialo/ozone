// Package yamlout builds YAML documents with a fixed key order, so generated CI files
// are deterministic and diff cleanly.
package yamlout

import (
	"bytes"
	"fmt"
	"strconv"

	"gopkg.in/yaml.v3"
)

// Map is an ordered mapping. Nil values are dropped, so optional keys can be passed inline.
type Map struct{ n *yaml.Node }

func NewMap() *Map { return &Map{n: &yaml.Node{Kind: yaml.MappingNode}} }

// M builds a map from alternating keys and values.
func M(kv ...any) *Map {
	m := NewMap()
	for i := 0; i+1 < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// Set appends a key; nil, empty maps and empty lists are skipped.
func (m *Map) Set(key string, v any) *Map {
	n := node(v)
	if n == nil {
		return m
	}
	m.n.Content = append(m.n.Content, scalar(key), n)
	return m
}

func (m *Map) Len() int { return len(m.n.Content) / 2 }

// Comment sets a head comment on the map.
func (m *Map) Comment(c string) *Map { m.n.HeadComment = c; return m }

// Flow renders the map inline: { a: 1 }.
func (m *Map) Flow() *Map { m.n.Style = yaml.FlowStyle; return m }

// Seq is an ordered list.
type Seq struct{ n *yaml.Node }

func S(items ...any) *Seq {
	s := &Seq{n: &yaml.Node{Kind: yaml.SequenceNode}}
	for _, it := range items {
		s.Add(it)
	}
	return s
}

func (s *Seq) Add(v any) *Seq {
	if n := node(v); n != nil {
		s.n.Content = append(s.n.Content, n)
	}
	return s
}

func (s *Seq) Len() int { return len(s.n.Content) }

func (s *Seq) Flow() *Seq { s.n.Style = yaml.FlowStyle; return s }

// Literal forces a block scalar (|) for multi-line scripts.
type Literal string

func node(v any) *yaml.Node {
	switch x := v.(type) {
	case nil:
		return nil
	case *Map:
		if x == nil || len(x.n.Content) == 0 {
			return nil
		}
		return x.n
	case *Seq:
		if x == nil || len(x.n.Content) == 0 {
			return nil
		}
		return x.n
	case []string:
		if len(x) == 0 {
			return nil
		}
		s := S()
		for _, e := range x {
			s.Add(e)
		}
		return s.n
	case Literal:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: string(x), Style: yaml.LiteralStyle}
	case string:
		return scalar(x)
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(x)}
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(x)}
	default:
		panic(fmt.Sprintf("yamlout: unsupported value %T", v))
	}
}

func scalar(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
}

// Encode renders a document with 2-space indentation, after an optional header comment.
func Encode(header string, root *Map) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(header)
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(root.n); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
