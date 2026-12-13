package build

import (
	"slices"
	"strings"
	"text/template/parse"
)

// valueRef is a top-level .Values name read by a template.
type valueRef struct {
	name string
	at   string // file:line
}

// valueRefs lists what templates read from .Values: .Values.x, $.Values.x and
// get / index / hasKey with a literal name. Helpers count only when included.
func valueRefs(helpers, templates []source) []valueRef {
	type def struct {
		tree *parse.Tree
		main bool // the body of a template file
	}
	defs := map[string]def{}
	var queue []string
	for i, f := range append(append([]source{}, helpers...), templates...) {
		trees := map[string]*parse.Tree{}
		t := parse.New(f.name)
		t.Mode = parse.SkipFuncCheck
		if _, err := t.Parse(string(f.data), "", "", trees); err != nil {
			continue // rendering reports syntax errors
		}
		for name, tree := range trees {
			defs[name] = def{tree, name == f.name}
			if name == f.name && i >= len(helpers) {
				queue = append(queue, name)
			}
		}
	}
	slices.Sort(queue)
	var out []valueRef
	seen := map[string]bool{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		d, ok := defs[name]
		if !ok || seen[name] {
			continue
		}
		seen[name] = true
		add := func(node parse.Node, value string) {
			loc, _ := d.tree.ErrorContext(node)
			if i := strings.LastIndex(loc, ":"); i > 0 {
				loc = loc[:i] // drop the column
			}
			out = append(out, valueRef{value, loc})
		}
		walk(d.tree.Root, add, func(included string) { queue = append(queue, included) })
	}
	return out
}

// valuesPath returns what follows "Values" in .Values... or $.Values...
func valuesPath(n parse.Node) ([]string, bool) {
	var id []string
	switch n := n.(type) {
	case *parse.FieldNode:
		id = n.Ident
	case *parse.VariableNode:
		if len(n.Ident) > 0 && n.Ident[0] == "$" {
			id = n.Ident[1:]
		}
	}
	if len(id) == 0 || id[0] != "Values" {
		return nil, false
	}
	return id[1:], true
}

func walk(n parse.Node, add func(parse.Node, string), include func(string)) {
	branch := func(b *parse.BranchNode) {
		walk(b.Pipe, add, include)
		walk(b.List, add, include)
		walk(b.ElseList, add, include)
	}
	switch n := n.(type) {
	case *parse.ListNode:
		if n != nil {
			for _, c := range n.Nodes {
				walk(c, add, include)
			}
		}
	case *parse.ActionNode:
		walk(n.Pipe, add, include)
	case *parse.IfNode:
		branch(&n.BranchNode)
	case *parse.RangeNode:
		branch(&n.BranchNode)
	case *parse.WithNode:
		branch(&n.BranchNode)
	case *parse.TemplateNode:
		include(n.Name)
		walk(n.Pipe, add, include)
	case *parse.PipeNode:
		if n != nil {
			for _, c := range n.Cmds {
				walk(c, add, include)
			}
		}
	case *parse.CommandNode:
		if fn, ok := n.Args[0].(*parse.IdentifierNode); ok && fn.Ident == "include" && len(n.Args) > 1 {
			if s, ok := n.Args[1].(*parse.StringNode); ok {
				include(s.Text)
			}
		}
		if fn, ok := n.Args[0].(*parse.IdentifierNode); ok && len(n.Args) >= 3 &&
			(fn.Ident == "get" || fn.Ident == "index" || fn.Ident == "hasKey") {
			if path, ok := valuesPath(n.Args[1]); ok && len(path) == 0 {
				if s, ok := n.Args[2].(*parse.StringNode); ok {
					add(n, s.Text)
				}
			}
		}
		for _, a := range n.Args {
			walk(a, add, include)
		}
	case *parse.ChainNode:
		walk(n.Node, add, include)
	case *parse.FieldNode, *parse.VariableNode:
		if path, ok := valuesPath(n); ok && len(path) > 0 {
			add(n, path[0])
		}
	}
}

// checkValues rejects names that can only ever be empty.
func (b *builder) checkValues(u *unit, helpers, templates []source, inputs map[string]any) {
	warned := map[string]bool{}
	for _, r := range valueRefs(helpers, templates) {
		_, declared := u.scope.vars[r.name]
		_, given := inputs[r.name]
		if !declared && !given {
			hint := "declare it as a variable or set it in a .tfvars file"
			if u.args != nil {
				hint = "declare it as a variable of the module and pass it as an argument"
			}
			b.errorf("%s: .Values.%s is not a variable here, so it is always empty (%s)", u.label(r.at), r.name, hint)
			continue
		}
		if u.args != nil && !given && !warned[r.name] {
			if _, atRoot := u.root.inputs[r.name]; atRoot {
				warned[r.name] = true
				b.warnf("%s: .Values.%s: the root has a value for %q but it is not passed to module %s, so templates see the variable's default (pass it, or pass null to silence this)", u.label(r.at), r.name, r.name, u.name)
			}
		}
	}
}
