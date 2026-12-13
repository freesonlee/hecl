package lang

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// SchemaSource supplies the body of provider-defined blocks. kind is
// "resource", "data", "ephemeral" or "provider"; provider is the value of the
// block's "provider" meta-argument, if any.
type SchemaSource interface {
	Block(kind, typ, provider string) (*Block, error)
}

// Emitter turns parsed documents into HCL.
type Emitter struct {
	Schemas SchemaSource
	// ResolveType answers typeOf / elementTypeOf references.
	ResolveType func(ref string, element bool) (string, error)
	Warn        func(line int, msg string)

	out    strings.Builder
	errors []error
}

// Emit returns the HCL for docs and every problem found.
func (e *Emitter) Emit(docs []*yaml.Node) (string, []error) {
	e.out.Reset()
	e.errors = nil
	for _, doc := range docs {
		merged, err := ApplyMerge(doc)
		if err != nil {
			e.fail(err)
			continue
		}
		for i := 0; i+1 < len(merged.Content); i += 2 {
			e.top(merged.Content[i], merged.Content[i+1])
		}
	}
	return e.out.String(), e.errors
}

func (e *Emitter) fail(err error) { e.errors = append(e.errors, err) }

func (e *Emitter) failf(n *yaml.Node, format string, args ...any) { e.fail(errf(n, format, args...)) }

var providerRefRe = regexp.MustCompile(`^\$\{(.*)\}$`)

func unwrap(s string) string {
	if m := providerRefRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return s
}

func (e *Emitter) top(k, v *yaml.Node) {
	parts := strings.SplitN(k.Value, ".", 2)
	kind, rest := parts[0], ""
	if len(parts) == 2 {
		rest = parts[1]
	}
	switch kind {
	case "resource", "data", "ephemeral":
		typ, name, ok := strings.Cut(rest, ".")
		if !ok || !IsIdent(typ) || !IsIdent(name) {
			e.failf(k, "%q must be %s.<type>.<name>", k.Value, kind)
			return
		}
		provider := ""
		if p := Get(v, "provider"); p != nil {
			provider = unwrap(p.Value)
		}
		body, err := e.Schemas.Block(kind, typ, provider)
		if err != nil {
			e.failf(k, "%s: %v", k.Value, err)
			return
		}
		e.blocks(kind, []string{typ, name}, v, WithMeta(body), k.Value, false)
	case "provider":
		if !IsIdent(rest) {
			e.failf(k, "%q must be provider.<name>", k.Value)
			return
		}
		body, err := e.Schemas.Block("provider", rest, "")
		if err != nil {
			e.failf(k, "%s: %v", k.Value, err)
			return
		}
		e.blocks(kind, []string{rest}, v, ProviderMeta(body), k.Value, true)
	case "module", "variable", "output", "check":
		if !IsIdent(rest) {
			e.failf(k, "%q must be %s.<name>", k.Value, kind)
			return
		}
		switch kind {
		case "module":
			e.blocks(kind, []string{rest}, v, moduleBlock, k.Value, false)
		case "variable":
			e.blocks(kind, []string{rest}, e.variable(k, v), variableBlock, k.Value, false)
		case "output":
			e.blocks(kind, []string{rest}, v, outputBlock, k.Value, false)
		case "check":
			e.blocks(kind, []string{rest}, v, checkBlock, k.Value, false)
		}
	case "locals":
		entries := v
		if rest != "" {
			entries = &yaml.Node{Kind: yaml.MappingNode, Line: k.Line, Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Tag: "!!str", Value: rest, Line: k.Line}, v,
			}}
		}
		if isNull(entries) {
			return
		}
		e.blocks(kind, nil, entries, open(), k.Value, false)
	case "terraform":
		if rest != "" {
			e.failf(k, "write %q as a mapping under \"terraform\"", k.Value)
			return
		}
		e.blocks(kind, nil, v, terraformBlock, k.Value, false)
	case "import":
		e.blocks(kind, nil, v, importBlock, k.Value, true)
	case "removed":
		e.blocks(kind, nil, v, removedBlock, k.Value, true)
	case "moved":
		if rest == "" {
			e.blocks(kind, nil, v, movedBlock, k.Value, true)
			return
		}
		from, err1 := Expr(rest)
		to, err2 := Expr(unwrap(v.Value))
		if v.Kind != yaml.ScalarNode || err1 != nil || err2 != nil {
			e.failf(k, "%q must map an old address to a new address", k.Value)
			return
		}
		fmt.Fprintf(&e.out, "moved {\nfrom = %s\nto = %s\n}\n\n", from, to)
	default:
		e.failf(k, "unknown top-level key %q (expected resource., data., module., variable., output., locals., provider., terraform, moved., import, removed, check. or ephemeral.)", k.Value)
	}
}

// blocks writes one top-level block, or several when list is allowed.
func (e *Emitter) blocks(kind string, labels []string, v *yaml.Node, spec *Block, where string, list bool) {
	items := []*yaml.Node{v}
	if list && v.Kind == yaml.SequenceNode {
		items = v.Content
	}
	for _, it := range items {
		e.out.WriteString(kind)
		for _, l := range labels {
			fmt.Fprintf(&e.out, " %q", l)
		}
		e.out.WriteByte(' ')
		e.body(it, spec, where)
		e.out.WriteString("\n\n")
	}
}

// body writes "{ ... }" for a mapping (or null) according to spec.
func (e *Emitter) body(v *yaml.Node, spec *Block, where string) {
	e.out.WriteString("{\n")
	defer e.out.WriteString("}")
	if v == nil || isNull(v) {
		return
	}
	if v.Kind != yaml.MappingNode {
		e.failf(v, "%s must be a mapping", where)
		return
	}
	for i := 0; i+1 < len(v.Content); i += 2 {
		e.entry(v.Content[i], v.Content[i+1], spec, where)
	}
}

func (e *Emitter) entry(k, v *yaml.Node, spec *Block, where string) {
	key := k.Value
	path := where + "." + key
	if raw, ok := strings.CutPrefix(key, "$"); ok && !strings.HasPrefix(key, "${") {
		if v.Kind != yaml.ScalarNode {
			e.failf(k, "%s: a $key takes a string of raw HCL", path)
			return
		}
		x, err := Expr(v.Value)
		if err != nil {
			e.failf(v, "%s: %v", path, err)
			return
		}
		e.assign(k, raw, x)
		return
	}
	if key == "dynamic" && len(spec.Blocks) > 0 {
		e.dynamic(k, v, spec, where)
		return
	}
	if nested, ok := spec.Blocks[key]; ok {
		e.nested(k, v, key, nested.Labels, nil, nested.Body, path)
		return
	}
	kind, known := spec.Attrs[key]
	if !known {
		if spec.ReadOnly[key] {
			e.failf(k, "%s is read-only (computed by the provider)", path)
			return
		}
		if !spec.Open {
			e.failf(k, "%s: unknown argument or block%s", path, suggest(key, spec))
			return
		}
	}
	var x string
	var err error
	switch kind {
	case Type:
		if v.Kind != yaml.ScalarNode || isNull(v) {
			e.failf(v, "%s must be a type expression string", path)
			return
		}
		x, err = Expr(unwrap(strings.TrimSpace(v.Value)))
	case Ref:
		x, err = e.value(v, true)
	default:
		// A multi-line script reads better as a heredoc, and a final newline
		// does not change what the shell runs.
		if key == "command" && v.Kind == yaml.ScalarNode && strings.Contains(v.Value, "\n") && !strings.HasSuffix(v.Value, "\n") {
			script := *v
			script.Value += "\n"
			v = &script
		}
		x, err = e.value(v, false)
	}
	if err != nil {
		if _, ok := err.(*Error); !ok {
			err = errf(v, "%s: %v", path, err)
		}
		e.fail(err)
		return
	}
	e.assign(k, key, x)
}

func (e *Emitter) assign(k *yaml.Node, name, x string) {
	if !IsIdent(name) {
		e.failf(k, "%q is not a valid argument name", name)
		return
	}
	fmt.Fprintf(&e.out, "%s = %s\n", name, x)
}

// nested writes a child block. A list repeats it; labels come from nested keys.
func (e *Emitter) nested(k, v *yaml.Node, name string, labelCount int, labels []string, spec *Block, path string) {
	if isNull(v) {
		return
	}
	if v.Kind == yaml.SequenceNode {
		for _, it := range v.Content {
			e.nested(k, it, name, labelCount, labels, spec, path)
		}
		return
	}
	if v.Kind != yaml.MappingNode {
		e.failf(v, "%s is a block: give it a mapping or a list of mappings (use \"dynamic\" to build blocks from an expression)", path)
		return
	}
	if len(labels) < labelCount {
		for i := 0; i+1 < len(v.Content); i += 2 {
			l := v.Content[i].Value
			e.nested(v.Content[i], v.Content[i+1], name, labelCount, append(labels[:len(labels):len(labels)], l), spec, path+"."+l)
		}
		return
	}
	e.out.WriteString(name)
	for _, l := range labels {
		s, err := Quoted(l)
		if err != nil {
			e.fail(errf(k, "%v", err))
			return
		}
		e.out.WriteString(" " + s)
	}
	e.out.WriteByte(' ')
	e.body(v, spec, path)
	e.out.WriteByte('\n')
}

func (e *Emitter) dynamic(k, v *yaml.Node, spec *Block, where string) {
	if v.Kind == yaml.SequenceNode {
		for _, it := range v.Content {
			e.dynamic(k, it, spec, where)
		}
		return
	}
	if v.Kind != yaml.MappingNode {
		e.failf(v, "%s.dynamic maps a block name to {for_each, content}", where)
		return
	}
	for i := 0; i+1 < len(v.Content); i += 2 {
		name, def := v.Content[i].Value, v.Content[i+1]
		target, ok := spec.Blocks[name]
		if !ok {
			e.failf(v.Content[i], "%s.dynamic.%s: there is no %q block here%s", where, name, name, suggest(name, spec))
			continue
		}
		defs := []*yaml.Node{def}
		if def.Kind == yaml.SequenceNode {
			defs = def.Content
		}
		for _, d := range defs {
			if Get(d, "for_each") == nil || Get(d, "content") == nil {
				e.failf(d, "%s.dynamic.%s needs for_each and content", where, name)
				continue
			}
			fmt.Fprintf(&e.out, "dynamic %q ", name)
			e.body(d, &Block{
				Attrs:  map[string]Kind{"for_each": Value, "iterator": Ref, "labels": Value},
				Blocks: map[string]*Nested{"content": block(target.Body)},
			}, where+".dynamic."+name)
			e.out.WriteByte('\n')
		}
	}
}

// value renders a YAML value as an HCL expression. With ref set, strings are
// expressions whether or not they are wrapped in ${}.
func (e *Emitter) value(v *yaml.Node, ref bool) (string, error) {
	switch v.Kind {
	case yaml.ScalarNode:
		switch v.Tag {
		case "!!null":
			return "null", nil
		case "!!bool":
			return strings.ToLower(v.Value), nil
		case "!!int", "!!float":
			return number(v)
		}
		var s string
		var err error
		if ref {
			s, err = Expr(unwrap(v.Value))
		} else {
			s, err = String(v.Value)
		}
		if err != nil {
			return "", errf(v, "%v", err)
		}
		return s, nil
	case yaml.SequenceNode:
		if len(v.Content) == 0 {
			return "[]", nil
		}
		var b strings.Builder
		b.WriteString("[\n")
		for _, c := range v.Content {
			s, err := e.value(c, ref)
			if err != nil {
				return "", err
			}
			b.WriteString(s + ",\n")
		}
		b.WriteString("]")
		return b.String(), nil
	case yaml.MappingNode:
		if len(v.Content) == 0 {
			return "{}", nil
		}
		var b strings.Builder
		b.WriteString("{\n")
		for i := 0; i+1 < len(v.Content); i += 2 {
			k, c := v.Content[i], v.Content[i+1]
			if raw, ok := strings.CutPrefix(k.Value, "$"); ok && !strings.HasPrefix(k.Value, "${") && c.Kind == yaml.ScalarNode {
				s, err := Expr(c.Value)
				if err != nil {
					return "", errf(c, "%v", err)
				}
				key, err := objectKey(raw, ref)
				if err != nil {
					return "", errf(k, "%v", err)
				}
				b.WriteString(key + " = " + s + "\n")
				continue
			}
			key, err := objectKey(k.Value, ref)
			if err != nil {
				return "", errf(k, "%v", err)
			}
			s, err := e.value(c, ref)
			if err != nil {
				return "", err
			}
			b.WriteString(key + " = " + s + "\n")
		}
		b.WriteString("}")
		return b.String(), nil
	}
	return "", errf(v, "unsupported YAML value")
}

var reserved = map[string]bool{"for": true, "true": true, "false": true, "null": true, "if": true}

func objectKey(k string, ref bool) (string, error) {
	if ref {
		return Expr(unwrap(k))
	}
	if inner, ok := WholeExpr(k); ok {
		x, err := Expr(inner)
		return "(" + x + ")", err
	}
	if IsIdent(k) && !reserved[k] {
		return k, nil
	}
	return Quoted(k)
}

// variable resolves typeOf / elementTypeOf into a plain "type".
func (e *Emitter) variable(k, v *yaml.Node) *yaml.Node {
	if v.Kind != yaml.MappingNode {
		return v
	}
	out := *v
	out.Content = nil
	var ref *yaml.Node
	element := false
	for i := 0; i+1 < len(v.Content); i += 2 {
		key, val := v.Content[i], v.Content[i+1]
		switch key.Value {
		case "typeOf", "elementTypeOf":
			ref, element = val, key.Value == "elementTypeOf"
		case "optional":
			if e.Warn != nil {
				e.Warn(key.Line, "\"optional\" has no meaning on a variable and was ignored (use default: null)")
			}
		default:
			out.Content = append(out.Content, key, val)
		}
	}
	if ref == nil {
		return &out
	}
	if e.ResolveType == nil {
		e.failf(ref, "typeOf is not available here")
		return &out
	}
	t, err := e.ResolveType(unwrap(ref.Value), element)
	if err != nil {
		e.failf(ref, "%s: %v", k.Value, err)
		return &out
	}
	res := *v
	res.Content = []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "type", Line: ref.Line},
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: t, Line: ref.Line},
	}
	for i := 0; i+1 < len(out.Content); i += 2 {
		if out.Content[i].Value != "type" {
			res.Content = append(res.Content, out.Content[i], out.Content[i+1])
		}
	}
	return &res
}

func suggest(key string, spec *Block) string {
	var names []string
	for n := range spec.Attrs {
		names = append(names, n)
	}
	for n := range spec.Blocks {
		names = append(names, n)
	}
	sort.Strings(names)
	best, bestD := "", 4
	for _, n := range names {
		if d := distance(key, n); d < bestD {
			best, bestD = n, d
		}
	}
	if best == "" {
		return ""
	}
	return fmt.Sprintf(" (did you mean %q?)", best)
}

func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
