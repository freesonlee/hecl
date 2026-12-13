package lang

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"

	"gopkg.in/yaml.v3"
)

// Error is a problem at a line of the rendered YAML.
type Error struct {
	Line int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

func errf(n *yaml.Node, format string, args ...any) error {
	return &Error{Line: n.Line, Msg: fmt.Sprintf(format, args...)}
}

// Parse reads every YAML document in src as a top-level mapping.
func Parse(src []byte) ([]*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(src))
	var docs []*yaml.Node
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("YAML: %s", strings.TrimPrefix(err.Error(), "yaml: "))
		}
		if len(doc.Content) == 0 || isNull(doc.Content[0]) {
			continue
		}
		budget := 200000
		root, err := resolve(doc.Content[0], &budget)
		if err != nil {
			return nil, err
		}
		if root.Kind != yaml.MappingNode {
			return nil, errf(root, "the top level must be a mapping of block addresses")
		}
		docs = append(docs, root)
	}
}

// resolve expands aliases and "<<" merge keys and rejects duplicate keys.
func resolve(n *yaml.Node, budget *int) (*yaml.Node, error) {
	if *budget--; *budget < 0 {
		return nil, errf(n, "document is too large (check for recursive aliases)")
	}
	if n.Kind == yaml.AliasNode {
		return resolve(n.Alias, budget)
	}
	out := *n
	out.Content = nil
	if n.Kind == yaml.MappingNode {
		index := map[string]int{}
		var merged []*yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			rv, err := resolve(v, budget)
			if err != nil {
				return nil, err
			}
			if k.Kind != yaml.ScalarNode {
				return nil, errf(k, "mapping keys must be strings (an unquoted {{ }} or ${ } may be the cause)")
			}
			if k.Tag == "!!merge" {
				if rv.Kind == yaml.SequenceNode {
					merged = append(merged, rv.Content...)
				} else {
					merged = append(merged, rv)
				}
				continue
			}
			if _, dup := index[k.Value]; dup {
				return nil, errf(k, "duplicate key %q (to repeat a block, give its key a list)", k.Value)
			}
			index[k.Value] = len(out.Content)
			out.Content = append(out.Content, k, rv)
		}
		for _, m := range merged {
			for i := 0; i+1 < len(m.Content); i += 2 {
				if _, ok := index[m.Content[i].Value]; !ok {
					index[m.Content[i].Value] = len(out.Content)
					out.Content = append(out.Content, m.Content[i], m.Content[i+1])
				}
			}
		}
		return &out, nil
	}
	for _, c := range n.Content {
		rc, err := resolve(c, budget)
		if err != nil {
			return nil, err
		}
		out.Content = append(out.Content, rc)
	}
	return &out, nil
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!null" }

// Get returns the value of key in a mapping, or nil.
func Get(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func allMappings(n *yaml.Node) bool {
	if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return false
	}
	for _, c := range n.Content {
		if c.Kind != yaml.MappingNode {
			return false
		}
	}
	return true
}

// deepMerge merges src over dst: mappings by key, lists of mappings by index.
func deepMerge(dst, src *yaml.Node) *yaml.Node {
	if isNull(src) {
		return dst
	}
	if isNull(dst) {
		return src
	}
	one := func(m *yaml.Node) *yaml.Node {
		return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Line: m.Line, Content: []*yaml.Node{m}}
	}
	switch {
	case allMappings(dst) && src.Kind == yaml.MappingNode:
		src = one(src)
	case allMappings(src) && dst.Kind == yaml.MappingNode:
		dst = one(dst)
	}
	switch {
	case allMappings(dst) && allMappings(src):
		out := *dst
		out.Content = append([]*yaml.Node(nil), dst.Content...)
		for i, s := range src.Content {
			if i < len(out.Content) {
				out.Content[i] = deepMerge(out.Content[i], s)
			} else {
				out.Content = append(out.Content, s)
			}
		}
		return &out
	case dst.Kind == yaml.MappingNode && src.Kind == yaml.MappingNode:
		out := *dst
		out.Content = append([]*yaml.Node(nil), dst.Content...)
	next:
		for i := 0; i+1 < len(src.Content); i += 2 {
			for j := 0; j+1 < len(out.Content); j += 2 {
				if out.Content[j].Value == src.Content[i].Value {
					out.Content[j+1] = deepMerge(out.Content[j+1], src.Content[i+1])
					continue next
				}
			}
			out.Content = append(out.Content, src.Content[i], src.Content[i+1])
		}
		return &out
	}
	return src
}

// ApplyMerge folds "_merge" keys into their surrounding mapping, recursively.
func ApplyMerge(n *yaml.Node) (*yaml.Node, error) {
	out := *n
	out.Content = nil
	var extra []*yaml.Node
	for i := 0; i < len(n.Content); i++ {
		if n.Kind == yaml.MappingNode {
			k, v := n.Content[i], n.Content[i+1]
			i++
			rv, err := ApplyMerge(v)
			if err != nil {
				return nil, err
			}
			if k.Value == "_merge" {
				if isNull(rv) {
					continue
				}
				if rv.Kind != yaml.MappingNode {
					return nil, errf(k, "_merge takes a mapping")
				}
				extra = append(extra, rv)
				continue
			}
			out.Content = append(out.Content, k, rv)
			continue
		}
		c, err := ApplyMerge(n.Content[i])
		if err != nil {
			return nil, err
		}
		out.Content = append(out.Content, c)
	}
	result := &out
	for _, e := range extra {
		result = deepMerge(result, e)
	}
	return result, nil
}

// number writes a YAML number as a plain HCL number literal.
func number(n *yaml.Node) (string, error) {
	s := strings.ReplaceAll(n.Value, "_", "")
	if i, ok := new(big.Int).SetString(s, 0); ok {
		// HCL has no octal or hex literals.
		return i.String(), nil
	}
	f, _, err := big.ParseFloat(s, 10, 200, big.ToNearestEven)
	if err != nil {
		return "", errf(n, "%q is not a finite number", n.Value)
	}
	return f.Text('f', -1), nil
}
