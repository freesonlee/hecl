package build

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// variable is a declaration found in HCL.
type variable struct {
	typ        string // source of the type constraint
	hasDefault bool
	def        any
}

type providerReq struct{ source, constraint string }

// scope is what a module directory declares.
type scope struct {
	vars      map[string]variable
	providers map[string]providerReq
}

func newScope() *scope {
	return &scope{vars: map[string]variable{}, providers: map[string]providerReq{}}
}

func (s *scope) clone() *scope {
	n := newScope()
	for k, v := range s.vars {
		n.vars[k] = v
	}
	for k, v := range s.providers {
		n.providers[k] = v
	}
	return n
}

// literal evaluates an expression that needs no variables or functions.
func literal(x hcl.Expression) (any, bool) {
	v, diags := x.Value(nil)
	if diags.HasErrors() || !v.IsWhollyKnown() {
		return nil, false
	}
	data, err := ctyjson.SimpleJSONValue{Value: v}.MarshalJSON()
	if err != nil {
		return nil, false
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, false
	}
	return out, true
}

// read adds the variables and required providers declared in HCL source.
func (s *scope) read(src []byte, name string) error {
	f, diags := hclsyntax.ParseConfig(src, name, hcl.InitialPos)
	if diags.HasErrors() {
		return fmt.Errorf("%s", diags.Error())
	}
	for _, b := range f.Body.(*hclsyntax.Body).Blocks {
		switch {
		case b.Type == "variable" && len(b.Labels) == 1:
			v := variable{}
			if a := b.Body.Attributes["type"]; a != nil {
				v.typ = string(a.Expr.Range().SliceBytes(src))
			}
			if a := b.Body.Attributes["default"]; a != nil {
				v.def, v.hasDefault = literal(a.Expr)
			}
			s.vars[b.Labels[0]] = v
		case b.Type == "terraform":
			for _, inner := range b.Body.Blocks {
				if inner.Type != "required_providers" {
					continue
				}
				for local, a := range inner.Body.Attributes {
					s.providers[local] = readRequirement(a.Expr)
				}
			}
		}
	}
	return nil
}

// readRequirement reads {source = "..", version = ".."}; other entries such as
// configuration_aliases are references and are ignored.
func readRequirement(x hcl.Expression) providerReq {
	var r providerReq
	if pairs, diags := hcl.ExprMap(x); !diags.HasErrors() {
		for _, p := range pairs {
			key := hcl.ExprAsKeyword(p.Key)
			if key == "" {
				if k, ok := literal(p.Key); ok {
					key, _ = k.(string)
				}
			}
			val, _ := literal(p.Value)
			str, _ := val.(string)
			switch key {
			case "source":
				r.source = str
			case "version":
				r.constraint = str
			}
		}
		return r
	}
	if v, ok := literal(x); ok {
		r.constraint, _ = v.(string)
	}
	return r
}

// readTfvars reads a .tfvars or .tfvars.json file.
func readTfvars(path string) (map[string]any, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if strings.HasSuffix(path, ".json") {
		if err := json.Unmarshal(src, &out); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return out, nil
	}
	f, diags := hclsyntax.ParseConfig(src, path, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, fmt.Errorf("%s", diags.Error())
	}
	attrs, diags := f.Body.JustAttributes()
	if diags.HasErrors() {
		return nil, fmt.Errorf("%s", diags.Error())
	}
	for name, a := range attrs {
		v, ok := literal(a.Expr)
		if !ok {
			return nil, fmt.Errorf("%s: %s must be a literal value", a.Range, name)
		}
		out[name] = v
	}
	return out, nil
}

// lookupType follows "var.field.field" through declared type constraints.
func lookupType(vars map[string]variable, path []string, element bool) (string, error) {
	v, ok := vars[path[0]]
	if !ok {
		return "", fmt.Errorf("variable %q is not declared", path[0])
	}
	if v.typ == "" {
		return "", fmt.Errorf("variable %q has no type", path[0])
	}
	src := []byte(v.typ)
	x, diags := hclsyntax.ParseExpression(src, path[0], hcl.InitialPos)
	if diags.HasErrors() {
		return "", fmt.Errorf("variable %q: %s", path[0], diags.Error())
	}
	unwrap := func(x hclsyntax.Expression) hclsyntax.Expression {
		if c, ok := x.(*hclsyntax.FunctionCallExpr); ok && c.Name == "optional" && len(c.Args) > 0 {
			return c.Args[0]
		}
		return x
	}
	x = unwrap(x)
	seen := path[0]
	for _, field := range path[1:] {
		c, ok := x.(*hclsyntax.FunctionCallExpr)
		if !ok || c.Name != "object" || len(c.Args) != 1 {
			return "", fmt.Errorf("%s is not an object, so it has no field %q", seen, field)
		}
		obj, ok := c.Args[0].(*hclsyntax.ObjectConsExpr)
		if !ok {
			return "", fmt.Errorf("%s has an unsupported object type", seen)
		}
		var next hclsyntax.Expression
		for _, item := range obj.Items {
			key := hcl.ExprAsKeyword(item.KeyExpr)
			if key == "" {
				if k, ok := literal(item.KeyExpr); ok {
					key, _ = k.(string)
				}
			}
			if key == field {
				next = item.ValueExpr
			}
		}
		if next == nil {
			return "", fmt.Errorf("%s has no field %q", seen, field)
		}
		x, seen = unwrap(next), seen+"."+field
	}
	if element {
		c, ok := x.(*hclsyntax.FunctionCallExpr)
		if !ok || len(c.Args) != 1 || (c.Name != "map" && c.Name != "list" && c.Name != "set") {
			return "", fmt.Errorf("%s is not a map, list or set", seen)
		}
		x = unwrap(c.Args[0])
	}
	return string(x.Range().SliceBytes(src)), nil
}

// checkType reports a value that cannot become the declared type, using the
// same conversion rules as Terraform and OpenTofu.
func checkType(typ string, value any) error {
	x, diags := hclsyntax.ParseExpression([]byte(typ), "type", hcl.InitialPos)
	if diags.HasErrors() {
		return nil // the engine reports bad type constraints
	}
	want, _, diags := typeexpr.TypeConstraintWithDefaults(x)
	if diags.HasErrors() {
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	have, err := ctyjson.ImpliedType(data)
	if err != nil {
		return err
	}
	v, err := ctyjson.Unmarshal(data, have)
	if err != nil {
		return err
	}
	if _, err := convert.Convert(v, want); err != nil {
		var pe cty.PathError
		if errors.As(err, &pe) && len(pe.Path) > 0 {
			return fmt.Errorf("at %s: %w", formatPath(pe.Path), err)
		}
		return err
	}
	return nil
}

func formatPath(p cty.Path) string {
	var b strings.Builder
	for _, step := range p {
		switch s := step.(type) {
		case cty.GetAttrStep:
			b.WriteString("." + s.Name)
		case cty.IndexStep:
			if s.Key.Type() == cty.String {
				fmt.Fprintf(&b, "[%q]", s.Key.AsString())
			} else {
				fmt.Fprintf(&b, "[%s]", s.Key.AsBigFloat().String())
			}
		}
	}
	return b.String()
}
