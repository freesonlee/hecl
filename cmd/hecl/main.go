// Command hecl builds .tf.yaml projects into OpenTofu / Terraform files.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/freesonlee/hecl/internal/build"
	"github.com/freesonlee/hecl/internal/schema"
)

const usage = `hecl - write OpenTofu / Terraform as Helm-templated YAML

  hecl build    [SRC] -o OUT [-f FILE.tfvars]...   render SRC into OUT
  hecl validate [SRC]        [-f FILE.tfvars]...   check SRC, write nothing
  hecl schema   TYPE [SRC]   [--data]              show a resource's arguments
  hecl skill install [--dir DIR]...                install the agent skill
  hecl version

SRC defaults to ".". Flags:
  -o DIR            output directory (build)
  -f FILE           variable file, repeatable; later files win
  --engine NAME     tofu or terraform (default: detected; or $HECL_ENGINE)
  --offline         never download provider schemas
  --include GLOB    also copy files with this name into the output, repeatable
  --emit-yaml       also write the rendered YAML next to each .tf (build)
  --data            TYPE is a data source (schema)
`

// version is set by scripts/release.sh.
var version = "dev"

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Print(usage)
		return 0
	}
	cmd := args[0]
	switch cmd {
	case "version", "--version":
		fmt.Println("hecl", version)
		return 0
	case "skill":
		return installSkill(args[1:])
	}
	if cmd != "build" && cmd != "validate" && cmd != "schema" {
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		return 2
	}
	var (
		out, engineName           string
		offline, emitYAML, isData bool
		varFiles, include         list
		rest                      []string
	)
	fl := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	fl.StringVar(&out, "o", "", "")
	fl.Var(&varFiles, "f", "")
	fl.Var(&include, "include", "")
	fl.StringVar(&engineName, "engine", os.Getenv("HECL_ENGINE"), "")
	fl.BoolVar(&offline, "offline", false, "")
	fl.BoolVar(&emitYAML, "emit-yaml", false, "")
	fl.BoolVar(&isData, "data", false, "")
	// Allow flags and positional arguments in any order.
	for todo := args[1:]; ; {
		if err := fl.Parse(todo); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n\n%s", err, usage)
			return 2
		}
		if fl.NArg() == 0 {
			break
		}
		rest, todo = append(rest, fl.Arg(0)), fl.Args()[1:]
	}

	typ := ""
	if cmd == "schema" {
		if len(rest) == 0 {
			fmt.Fprint(os.Stderr, "schema needs a resource type\n")
			return 2
		}
		typ, rest = rest[0], rest[1:]
	}
	src := "."
	if len(rest) > 0 {
		src = rest[0]
	}
	if len(rest) > 1 || (cmd == "build" && out == "") || (cmd != "build" && out != "") {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}

	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	eng, err := detectEngine(engineName, src)
	if err != nil {
		return fail(err)
	}
	cache, err := schema.CacheDir()
	if err != nil {
		return fail(err)
	}
	logf := func(s string) { fmt.Fprintln(os.Stderr, s) }
	store := &schema.Store{
		Dir: cache, Offline: offline, Log: logf,
		Engine: func() (schema.Engine, error) {
			if eng.Path == "" {
				return eng, fmt.Errorf("%s was not found on PATH; it is needed to download provider schemas", eng.Name)
			}
			return eng, nil
		},
	}

	if cmd == "schema" {
		if err := showSchema(os.Stdout, store, eng, src, typ, isData); err != nil {
			return fail(err)
		}
		return 0
	}

	res, err := build.Run(build.Options{
		Src: src, Out: out, VarFiles: varFiles, Include: include, EmitYAML: emitYAML,
		Engine: eng, Store: store,
		Warn: func(s string) { fmt.Fprintln(os.Stderr, "warning:", s) },
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", strings.ReplaceAll(err.Error(), "\n", "\n  "))
		fmt.Fprintf(os.Stderr, "%s failed; nothing was written\n", cmd)
		return 1
	}
	if cmd == "build" {
		if err := build.Write(out, res.Files); err != nil {
			return fail(err)
		}
		fmt.Printf("built %d generated and %d copied file(s) into %s (%s)\n", res.Generated, len(res.Files)-res.Generated, out, eng.Name)
		return 0
	}
	fmt.Printf("ok: %d file(s) generated (%s)\n", res.Generated, eng.Name)
	return 0
}

// detectEngine picks tofu or terraform: the flag, then hints in the project,
// then whichever is installed.
func detectEngine(name, src string) (schema.Engine, error) {
	if name != "" {
		base := strings.TrimSuffix(filepath.Base(name), ".exe")
		if base != "tofu" && base != "terraform" {
			return schema.Engine{}, fmt.Errorf("--engine must be tofu or terraform (or a path to one), not %q", name)
		}
		path, _ := exec.LookPath(name)
		return schema.Engine{Name: base, Path: path}, nil
	}
	hint := ""
	abs, err := filepath.Abs(src)
	if err != nil {
		return schema.Engine{}, err
	}
	for d := abs; hint == ""; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".opentofu-version")); err == nil {
			hint = "tofu"
		} else if _, err := os.Stat(filepath.Join(d, ".terraform-version")); err == nil {
			hint = "terraform"
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	if hint == "" {
		for _, pattern := range []string{"*.tofu", "*/*.tofu"} {
			if m, _ := filepath.Glob(filepath.Join(abs, pattern)); len(m) > 0 {
				hint = "tofu"
			}
		}
	}
	if hint == "" {
		for _, pattern := range []string{".terraform.lock.hcl", "*/.terraform.lock.hcl"} {
			matches, _ := filepath.Glob(filepath.Join(abs, pattern))
			for _, m := range matches {
				for addr := range schema.ReadLock(m) {
					if strings.HasPrefix(addr, "registry.opentofu.org/") {
						hint = "tofu"
					} else if strings.HasPrefix(addr, "registry.terraform.io/") && hint == "" {
						hint = "terraform"
					}
				}
			}
		}
	}
	candidates := []string{"tofu", "terraform"}
	if hint != "" {
		// A hint is binding: the two engines use different registries.
		candidates = []string{hint}
	}
	for _, c := range candidates {
		if path, err := exec.LookPath(c); err == nil {
			return schema.Engine{Name: c, Path: path}, nil
		}
	}
	return schema.Engine{Name: candidates[0]}, nil
}

// showSchema prints the arguments and blocks of a resource type.
func showSchema(w io.Writer, store *schema.Store, eng schema.Engine, src, typ string, isData bool) error {
	p, err := build.LookupSchema(store, eng, src, typ, isData)
	if err != nil {
		return err
	}
	printBlock(w, p, "")
	return nil
}

func printBlock(w io.Writer, b *schema.Block, indent string) {
	names := make([]string, 0, len(b.Attributes))
	for n := range b.Attributes {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, want := range []string{"required", "optional", "read-only"} {
		for _, n := range names {
			a := b.Attributes[n]
			use := "read-only"
			if a.Required {
				use = "required"
			} else if a.Optional {
				use = "optional"
			}
			if use != want {
				continue
			}
			t := a.Type
			if t == nil {
				t = a.NestedType
			}
			fmt.Fprintf(w, "%s%s  %s  %s\n", indent, n, use, t)
		}
	}
	blocks := make([]string, 0, len(b.BlockTypes))
	for n := range b.BlockTypes {
		blocks = append(blocks, n)
	}
	slices.Sort(blocks)
	for _, n := range blocks {
		t := b.BlockTypes[n]
		use := "optional"
		if t.MinItems > 0 {
			use = "required"
		}
		fmt.Fprintf(w, "%s%s:  # block, %s, %s\n", indent, n, t.Nesting, use)
		printBlock(w, t.Block, indent+"  ")
	}
}
