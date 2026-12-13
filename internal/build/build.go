// Package build turns a tree of .tf.yaml and .tf files into a Terraform /
// OpenTofu configuration tree.
package build

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"gopkg.in/yaml.v3"

	"github.com/freesonlee/hecl/internal/lang"
	"github.com/freesonlee/hecl/internal/schema"
)

// Options configures a build.
type Options struct {
	Src      string
	Out      string // empty: check only
	VarFiles []string
	Include  []string // extra base-name globs to carry into the output
	EmitYAML bool     // also write the rendered YAML
	Engine   schema.Engine
	Store    *schema.Store
	Warn     func(string)
}

// Result is a finished build.
type Result struct {
	Files     map[string][]byte // slash paths relative to the output root
	Generated int
}

const (
	suffix       = ".tf.yaml"
	moduleOutDir = "gen_modules"
	maxDepth     = 8
)

type builder struct {
	Options
	res    Result
	origin map[string]string
	errs   []string
	seen   map[string]bool // messages already reported
	legacy []string
}

// unit is one module being rendered: a root module or a module instance.
type unit struct {
	dir    string // source directory
	rel    string // output directory, relative to the output root
	parent *unit
	root   *unit
	name   string         // module block name, for instances
	args   map[string]any // module arguments; nil for root modules
	scope  *scope
	locks  map[string]string
	inputs map[string]any // tfvars or arguments
}

func (b *builder) errorf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if !b.seen[msg] {
		b.seen[msg] = true
		b.errs = append(b.errs, msg)
	}
}

func (b *builder) warnf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if !b.seen[msg] && b.Warn != nil {
		b.seen[msg] = true
		b.Warn(msg)
	}
}

// Run renders everything in memory. It returns an error, and no files, if
// anything at all is wrong.
func Run(o Options) (*Result, error) {
	src, err := filepath.Abs(o.Src)
	if err != nil {
		return nil, err
	}
	o.Src = src
	if o.Out != "" {
		if o.Out, err = filepath.Abs(o.Out); err != nil {
			return nil, err
		}
		if o.Out == o.Src || strings.HasPrefix(o.Src+string(filepath.Separator), o.Out+string(filepath.Separator)) {
			return nil, fmt.Errorf("the output directory must not contain the source directory")
		}
	}
	if st, err := os.Stat(o.Src); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("source %s is not a directory", o.Src)
	}
	b := &builder{Options: o, res: Result{Files: map[string][]byte{}}, origin: map[string]string{}, seen: map[string]bool{}}
	var vars = map[string]any{}
	for _, f := range o.VarFiles {
		v, err := readTfvars(f)
		if err != nil {
			return nil, err
		}
		maps.Copy(vars, v)
	}

	err = filepath.WalkDir(o.Src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if path != o.Src && b.skipDir(path, d.Name()) {
			return fs.SkipDir
		}
		rel, _ := filepath.Rel(o.Src, path)
		child := slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), "modules")
		templates := templatesIn(path)
		if child {
			// Templated child modules are only built where they are used.
			if len(templates) > 0 {
				return fs.SkipDir
			}
			b.copyDir(path, rel)
			return nil
		}
		b.copyDir(path, rel)
		if len(templates) > 0 {
			u := &unit{dir: path, rel: rel}
			u.root = u
			b.unit(u, vars, 0)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(b.legacy) > 0 {
		b.warnf("skipped %d previously generated .tf file(s), such as %s", len(b.legacy), b.legacy[0])
	}
	if len(b.errs) > 0 {
		return nil, errors.New(strings.Join(b.errs, "\n"))
	}
	return &b.res, nil
}

func (b *builder) skipDir(path, name string) bool {
	if strings.HasPrefix(name, ".") || name == "node_modules" || name == moduleOutDir || path == b.Out {
		return true
	}
	_, err := os.Stat(filepath.Join(path, manifestName))
	return err == nil // another build's output
}

// filesIn lists the regular files (following symlinks) of dir.
func filesIn(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		if st, err := os.Stat(filepath.Join(dir, e.Name())); err == nil && st.Mode().IsRegular() {
			out = append(out, e.Name())
		}
	}
	return out
}

func templatesIn(dir string) []string {
	var out []string
	for _, n := range filesIn(dir) {
		if strings.HasSuffix(n, suffix) && !strings.HasPrefix(n, ".") && !strings.HasPrefix(n, "_") {
			out = append(out, n)
		}
	}
	return out
}

var carried = []string{"*.tf", "*.tf.json", "*.tofu", "*.tofu.json", "*.tfvars", "*.tfvars.json", "*.hcl", "*.tftpl"}

func (b *builder) carries(name string) bool {
	if strings.HasPrefix(name, ".") && name != ".terraform.lock.hcl" {
		return false
	}
	for _, p := range append(carried, b.Include...) {
		if ok, _ := filepath.Match(p, name); ok {
			return true
		}
	}
	return false
}

func (b *builder) copyDir(dir, rel string) {
	for _, n := range filesIn(dir) {
		if !b.carries(n) {
			continue
		}
		path := filepath.Join(dir, n)
		data, err := os.ReadFile(path)
		if err != nil {
			b.errorf("%v", err)
			continue
		}
		if bytes.Contains(data[:min(len(data), 400)], []byte("AUTO-GENERATED FILE - DO NOT EDIT DIRECTLY")) {
			b.legacy = append(b.legacy, b.short(path))
			continue
		}
		b.add(filepath.Join(rel, n), data, b.short(path))
	}
}

func (b *builder) add(rel string, data []byte, origin string) {
	rel = filepath.ToSlash(filepath.Clean(rel))
	if prev, ok := b.origin[rel]; ok {
		b.errorf("%s: would be written by both %s and %s", rel, prev, origin)
		return
	}
	b.origin[rel] = origin
	b.res.Files[rel] = data
}

func (b *builder) short(path string) string {
	if r, err := filepath.Rel(b.Src, path); err == nil {
		return filepath.ToSlash(r)
	}
	return path
}

// helpers collects _*.tpl files from the source root down to dir.
func (b *builder) helpers(dir string) []source {
	var dirs []string
	for d := dir; ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if d == b.Src || d == filepath.Dir(d) || !strings.HasPrefix(d, b.Src) {
			break
		}
	}
	slices.Reverse(dirs)
	var out []source
	for _, d := range dirs {
		for _, n := range filesIn(d) {
			if strings.HasPrefix(n, "_") && strings.HasSuffix(n, ".tpl") {
				if data, err := os.ReadFile(filepath.Join(d, n)); err == nil {
					out = append(out, source{b.short(filepath.Join(d, n)), data})
				}
			}
		}
	}
	return out
}

// declared reads the plain HCL files of a module.
func (b *builder) declared(dir string) *scope {
	s := newScope()
	names := filesIn(dir)
	for _, n := range names {
		tofu := strings.HasSuffix(n, ".tofu")
		if !strings.HasSuffix(n, ".tf") && !(tofu && b.Engine.Name == "tofu") {
			continue
		}
		// OpenTofu ignores x.tf when x.tofu exists.
		if !tofu && b.Engine.Name == "tofu" && slices.Contains(names, strings.TrimSuffix(n, ".tf")+".tofu") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil || bytes.Contains(data[:min(len(data), 400)], []byte("AUTO-GENERATED FILE - DO NOT EDIT DIRECTLY")) {
			continue
		}
		if err := s.read(data, b.short(filepath.Join(dir, n))); err != nil {
			b.errorf("%v", err)
		}
	}
	return s
}

type parsed struct {
	name string // source path
	out  string // output path
	text string // rendered YAML
	docs []*yaml.Node
}

func (u *unit) label(name string) string {
	if u.args == nil {
		return name
	}
	return fmt.Sprintf("%s [module %s]", name, u.name)
}

// values is what var.* will be: declared defaults overlaid with inputs.
func values(s *scope, inputs map[string]any) map[string]any {
	out := map[string]any{}
	for name, v := range s.vars {
		if v.hasDefault {
			out[name] = v.def
		}
	}
	maps.Copy(out, inputs)
	return out
}

func (b *builder) unit(u *unit, rootVars map[string]any, depth int) {
	u.scope = b.declared(u.dir)
	if u.parent != nil {
		for local, r := range u.parent.scope.providers {
			if _, ok := u.scope.providers[local]; !ok {
				u.scope.providers[local] = r
			}
		}
	}
	u.locks = map[string]string{}
	if u.parent != nil {
		maps.Copy(u.locks, u.parent.locks)
	}
	if b.Out != "" {
		maps.Copy(u.locks, schema.ReadLock(filepath.Join(b.Out, u.rel, ".terraform.lock.hcl")))
	}
	maps.Copy(u.locks, schema.ReadLock(filepath.Join(u.dir, ".terraform.lock.hcl")))

	inputs := u.args
	if inputs == nil {
		inputs = map[string]any{}
		names := filesIn(u.dir)
		slices.SortStableFunc(names, func(x, y string) int {
			// terraform.tfvars first, then *.auto.tfvars in name order.
			rank := func(n string) int {
				if strings.HasPrefix(n, "terraform.tfvars") {
					return 0
				}
				return 1
			}
			return rank(x) - rank(y)
		})
		for _, n := range names {
			if n == "terraform.tfvars" || n == "terraform.tfvars.json" ||
				strings.HasSuffix(n, ".auto.tfvars") || strings.HasSuffix(n, ".auto.tfvars.json") {
				v, err := readTfvars(filepath.Join(u.dir, n))
				if err != nil {
					b.errorf("%v", err)
					return
				}
				maps.Copy(inputs, v)
			}
		}
		maps.Copy(inputs, rootVars)
	}

	u.inputs = inputs
	helpers := b.helpers(u.dir)
	var varFiles, all []source
	for _, n := range templatesIn(u.dir) {
		data, err := os.ReadFile(filepath.Join(u.dir, n))
		if err != nil {
			b.errorf("%v", err)
			return
		}
		s := source{b.short(filepath.Join(u.dir, n)), data}
		all = append(all, s)
		if strings.HasPrefix(n, "variables") {
			varFiles = append(varFiles, s)
		}
	}

	// Variables first: their defaults are part of .Values everywhere else.
	if len(varFiles) > 0 {
		before := len(b.errs)
		files := b.parse(u, helpers, varFiles, values(u.scope, inputs))
		for _, f := range files {
			if text := b.emit(u, f); text != nil {
				if err := u.scope.read(text, f.name); err != nil {
					b.errorf("%s: %v", u.label(f.name), err)
				}
			}
		}
		if len(b.errs) > before {
			return
		}
	}

	if u.args != nil {
		for name := range u.args {
			if _, ok := u.scope.vars[name]; !ok {
				b.errorf("module %s (%s): it has no variable %q", u.name, b.short(u.dir), name)
			}
		}
		for name, v := range u.scope.vars {
			if _, ok := u.args[name]; !ok && !v.hasDefault {
				b.errorf("module %s (%s): variable %q has no default and no argument", u.name, b.short(u.dir), name)
			}
		}
	}

	b.checkValues(u, helpers, all, inputs)
	if u.args == nil {
		before := len(b.errs)
		for _, name := range slices.Sorted(maps.Keys(inputs)) {
			if v, ok := u.scope.vars[name]; ok && v.typ != "" {
				if err := checkType(v.typ, inputs[name]); err != nil {
					b.errorf("%s: the value of var.%s does not match its type: %v", b.short(u.dir), name, err)
				}
			}
		}
		if len(b.errs) > before {
			return
		}
	}
	vals := values(u.scope, inputs)
	files := b.parse(u, helpers, all, vals)
	for _, f := range files {
		for _, doc := range f.docs {
			b.requirements(u, doc)
			isVarFile := strings.HasPrefix(filepath.Base(f.name), "variables")
			for i := 0; !isVarFile && i+1 < len(doc.Content); i += 2 {
				if k := doc.Content[i]; strings.HasPrefix(k.Value, "variable.") && lang.Get(doc.Content[i+1], "default") != nil {
					b.errorf("%s: %s: a variable with a default must be declared in a .tf or variables*.tf.yaml file, so that .Values can include it", u.label(f.name), k.Value)
				}
			}
		}
	}
	for _, f := range files {
		for _, doc := range f.docs {
			for i := 0; i+1 < len(doc.Content); i += 2 {
				if name, ok := strings.CutPrefix(doc.Content[i].Value, "module."); ok {
					b.module(u, f, name, doc.Content[i+1], vals, depth)
				}
			}
		}
	}
	for _, f := range files {
		text := b.emit(u, f)
		if text == nil {
			continue
		}
		header := fmt.Sprintf("# Generated by hecl from %s. Do not edit.\n\n", f.name)
		if u.args != nil {
			header = fmt.Sprintf("# Generated by hecl from %s for module %q. Do not edit.\n\n", f.name, u.name)
		}
		b.add(f.out, append([]byte(header), text...), u.label(f.name))
		b.res.Generated++
		if b.EmitYAML {
			b.add(f.out+".rendered.yaml", []byte(f.text), u.label(f.name))
		}
	}
}

var yamlLine = regexp.MustCompile(`line (\d+)`)

// parse renders templates and parses the YAML of those that produced any.
func (b *builder) parse(u *unit, helpers, templates []source, vals map[string]any) []parsed {
	out, err := render(helpers, templates, vals)
	if err != nil {
		b.errorf("%s: %v", u.label(b.short(u.dir)), err)
		return nil
	}
	var res []parsed
	for _, t := range templates {
		text := out[t.name]
		docs, err := lang.Parse([]byte(text))
		if err != nil {
			line := 0
			if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
				line, _ = strconv.Atoi(m[1])
			}
			b.errorf("%s: %v%s", u.label(t.name), err, snippet(text, line))
			continue
		}
		if len(docs) == 0 {
			continue
		}
		// x.tf.yaml becomes x.tf, or x.gen.tf beside a hand-written x.tf.
		base := strings.TrimSuffix(filepath.Base(t.name), suffix)
		name := base + ".tf"
		if _, taken := b.res.Files[filepath.ToSlash(filepath.Join(u.rel, name))]; taken {
			name = base + ".gen.tf"
		}
		res = append(res, parsed{name: t.name, out: filepath.Join(u.rel, name), text: text, docs: docs})
	}
	return res
}

// emit converts one rendered file to formatted HCL, or reports why not.
func (b *builder) emit(u *unit, f parsed) []byte {
	e := &lang.Emitter{
		Schemas: schemas{store: b.Store, eng: b.Engine, scope: u.scope, locks: u.locks},
		Warn:    func(line int, msg string) { b.warnf("%s: line %d: %s", f.name, line, msg) },
		ResolveType: func(ref string, element bool) (string, error) {
			prefix, rest, _ := strings.Cut(ref, ".")
			var from *unit
			switch prefix {
			case "rootVar":
				from = u.root
			case "parentVar":
				from = u.parent
			}
			if from == nil || rest == "" {
				return "", fmt.Errorf("%q must be ${rootVar.name...} or, inside a module, ${parentVar.name...}", ref)
			}
			return lookupType(from.scope.vars, strings.Split(rest, "."), element)
		},
	}
	text, errs := e.Emit(f.docs)
	for _, err := range errs {
		var le *lang.Error
		if errors.As(err, &le) {
			b.errorf("%s: rendered %v%s", u.label(f.name), err, snippet(f.text, le.Line))
		} else {
			b.errorf("%s: %v", u.label(f.name), err)
		}
	}
	if len(errs) > 0 {
		return nil
	}
	formatted := hclwrite.Format([]byte(strings.TrimRight(text, "\n") + "\n"))
	if _, diags := hclsyntax.ParseConfig(formatted, f.out, hcl.InitialPos); diags.HasErrors() {
		b.errorf("%s: produced invalid HCL (please report this): %s", u.label(f.name), diags.Error())
		return nil
	}
	return formatted
}

// requirements records required_providers declared in a rendered document.
func (b *builder) requirements(u *unit, doc *yaml.Node) {
	rp := lang.Get(lang.Get(doc, "terraform"), "required_providers")
	if rp == nil {
		return
	}
	for i := 0; i+1 < len(rp.Content); i += 2 {
		local, v := rp.Content[i].Value, rp.Content[i+1]
		r := providerReq{}
		if v.Kind == yaml.ScalarNode {
			r.constraint = v.Value
		}
		if s := lang.Get(v, "source"); s != nil {
			r.source = s.Value
		}
		if c := lang.Get(v, "version"); c != nil {
			r.constraint = c.Value
		}
		u.scope.providers[local] = r
	}
}

func isLocal(source string) bool {
	return strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../")
}

// module builds an instance of a templated module and points "source" at it.
func (b *builder) module(u *unit, f parsed, name string, block *yaml.Node, vals map[string]any, depth int) {
	src := lang.Get(block, "source")
	if src == nil || !isLocal(src.Value) {
		return
	}
	dir := filepath.Join(u.dir, filepath.FromSlash(src.Value))
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		b.errorf("%s: module %s: source %q is not a directory", u.label(f.name), name, src.Value)
		return
	}
	setSource := func(target string) {
		r, err := filepath.Rel(u.rel, target)
		if err != nil {
			b.errorf("%s: module %s: %v", u.label(f.name), name, err)
			return
		}
		r = filepath.ToSlash(r)
		if !strings.HasPrefix(r, "../") {
			r = "./" + r
		}
		src.Value = r
	}
	if len(templatesIn(dir)) == 0 {
		// A plain module stays where it is in the mirrored tree.
		if u.args != nil {
			r, err := filepath.Rel(b.Src, dir)
			if err != nil || strings.HasPrefix(r, "..") {
				b.errorf("%s: module %s: source %q is outside the source directory", u.label(f.name), name, src.Value)
				return
			}
			setSource(r)
		}
		return
	}
	if depth >= maxDepth {
		b.errorf("%s: module %s: modules are nested more than %d deep (is there a cycle?)", u.label(f.name), name, maxDepth)
		return
	}
	if !lang.IsIdent(name) {
		b.errorf("%s: %q is not a valid module name", u.label(f.name), name)
		return
	}
	args := map[string]any{}
	for i := 0; i+1 < len(block.Content); i += 2 {
		switch k := block.Content[i].Value; k {
		case "source", "version", "providers", "depends_on", "count", "for_each", "_merge":
		default:
			merged, err := lang.ApplyMerge(block)
			if err != nil {
				b.errorf("%s: module %s: %v", u.label(f.name), name, err)
				return
			}
			args[k] = b.argument(u, f, lang.Get(merged, k), vals)
		}
	}
	child := &unit{
		dir: dir, rel: filepath.Join(u.rel, moduleOutDir, name),
		parent: u, root: u.root, name: name, args: args,
	}
	// Carry the module's own plain files into the instance.
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if path != dir && (b.skipDir(path, d.Name()) || d.Name() == "tests" || len(templatesIn(path)) > 0) {
			return fs.SkipDir
		}
		r, _ := filepath.Rel(dir, path)
		b.copyDir(path, filepath.Join(child.rel, r))
		return nil
	})
	b.unit(child, nil, depth+1)
	setSource(child.rel)
}

var varRef = regexp.MustCompile(`^\$\{\s*var\.([A-Za-z_][A-Za-z0-9_-]*)((?:\.[A-Za-z_][A-Za-z0-9_-]*)*)\s*\}$`)

// argument is the build-time value of a module argument. A reference to a
// variable takes its value; anything only known at apply time stays a "${...}"
// string.
func (b *builder) argument(u *unit, f parsed, n *yaml.Node, vals map[string]any) any {
	switch n.Kind {
	case yaml.MappingNode:
		m := map[string]any{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			m[n.Content[i].Value] = b.argument(u, f, n.Content[i+1], vals)
		}
		return m
	case yaml.SequenceNode:
		l := []any{}
		for _, c := range n.Content {
			l = append(l, b.argument(u, f, c, vals))
		}
		return l
	}
	switch n.Tag {
	case "!!str":
		m := varRef.FindStringSubmatch(n.Value)
		if m == nil {
			return n.Value
		}
		v, ok := vals[m[1]]
		if !ok {
			b.warnf("%s: var.%s has no value at build time, so templates see the text %q (pass it with -f)", u.label(f.name), m[1], n.Value)
			return n.Value
		}
		for _, field := range strings.Split(strings.TrimPrefix(m[2], "."), ".") {
			if field != "" {
				obj, _ := v.(map[string]any)
				v = obj[field]
			}
		}
		return deepCopy(v)
	case "!!null":
		return nil
	}
	var v any
	if err := n.Decode(&v); err != nil {
		return n.Value
	}
	switch x := v.(type) {
	case int:
		return float64(x) // Helm values hold numbers as float64
	case int64:
		return float64(x)
	case uint64:
		return float64(x)
	}
	return v
}
