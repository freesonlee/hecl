package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freesonlee/hecl/internal/schema"
)

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		if err := writeFile(filepath.Join(root, name), []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
}

// options uses a hand-made schema cache, so tests need no engine or network.
func options(t *testing.T, src string) Options {
	cache := t.TempDir()
	write(t, cache, map[string]string{
		"schemas/registry.opentofu.org/hashicorp/x/1.0.0.json": `{"resource_schemas":{"x_thing":{"block":{"attributes":{"name":{"type":"string","required":true}}}}}}`,
	})
	return Options{Src: src, Engine: schema.Engine{Name: "tofu"}, Store: &schema.Store{Dir: cache, Offline: true}}
}

var project = map[string]string{
	"_h.tpl":               `{{- define "n" -}}{{ .Values.project }}{{- end -}}`,
	"app/variables.tf":     "variable \"project\" { type = string }\nvariable \"regions\" {\n type = map(object({ size = number }))\n}\nvariable \"tier\" { default = \"basic\" }\n",
	"app/terraform.tfvars": "project = \"p\" # comment\nregions = {\n  east = { size = 1 }\n  west = { size = 2 }\n}\n",
	"app/main.tf.yaml": `
{{- range $k, $v := .Values.regions }}
module.r_{{ $k }}:
  source: ../modules/region
  project: ${var.project}
  size: {{ $v.size }}
  region: ${var.regions.{{ $k }}}
  tier: ${var.tier}
{{- end }}
`,
	"modules/region/vars.tf": "variable \"project\" {}\nvariable \"size\" {}\nvariable \"tier\" {}\n",
	"modules/region/variables.tf.yaml": `
variable.region:
  elementTypeOf: ${rootVar.regions}
`,
	"modules/region/main.tf.yaml": `
resource.x_thing.a:
  name: '{{ include "n" . }}-{{ .Values.region.size }}-{{ .Values.tier }}'
`,
}

func TestModuleInstances(t *testing.T) {
	src := t.TempDir()
	write(t, src, project)
	res, err := Run(options(t, src))
	if err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"app/main.tf":                         `source  = "./gen_modules/r_west"`,
		"app/gen_modules/r_west/main.tf":      `name = "p-2-basic"`,
		"app/gen_modules/r_east/main.tf":      `name = "p-1-basic"`,
		"app/gen_modules/r_east/variables.tf": `size = number`,
		"app/gen_modules/r_east/vars.tf":      `variable "size"`,
		"app/variables.tf":                    `variable "regions"`,
	} {
		if got := string(res.Files[file]); !strings.Contains(got, want) {
			t.Errorf("%s: missing %q in:\n%s", file, want, got)
		}
	}
	if _, ok := res.Files["modules/region/main.tf"]; ok {
		t.Error("a templated module must not be built in place")
	}
}

func TestErrors(t *testing.T) {
	for name, c := range map[string]struct{ file, text, want string }{
		"typo":       {"app/o.tf.yaml", "locals.a: {{ .Values.projcet }}", ".Values.projcet is not a variable"},
		"not passed": {"modules/region/o.tf.yaml", "locals.a: {{ .Values.regions }}", ".Values.regions is not a variable"},
		"bad type":   {"app/x.auto.tfvars", "regions = { a = { size = \"big\" } }", "does not match its type"},
		"extra arg":  {"app/o.tf.yaml", "module.z: {source: ../modules/region, project: a, size: 1, tier: b, region: {size: 1}, nope: 1}", `no variable "nope"`},
		"fail":       {"app/o.tf.yaml", `{{ fail "stop here" }}`, "stop here"},
		"schema":     {"app/o.tf.yaml", "resource.x_thing.b: {colour: red}", "unknown argument"},
		"default":    {"app/o.tf.yaml", "variable.late: {default: 1}", "variables*.tf.yaml"},
	} {
		src := t.TempDir()
		write(t, src, project)
		write(t, src, map[string]string{c.file: c.text})
		res, err := Run(options(t, src))
		if err == nil || res != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

func TestWrite(t *testing.T) {
	out := t.TempDir()
	if err := Write(out, map[string][]byte{"a.tf": []byte("1"), "m/b.tf": []byte("2")}); err != nil {
		t.Fatal(err)
	}
	write(t, out, map[string]string{"terraform.tfstate": "state", "mine.tf": "mine"})
	if err := Write(out, map[string][]byte{"a.tf": []byte("3")}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"a.tf": true, "terraform.tfstate": true, "mine.tf": true, "m/b.tf": false, "m": false} {
		if _, err := os.Stat(filepath.Join(out, name)); (err == nil) != want {
			t.Errorf("%s: exists = %v", name, err == nil)
		}
	}
	if err := Write(out, map[string][]byte{"mine.tf": []byte("x")}); err == nil {
		t.Error("overwrote a file hecl did not write")
	}
	other := t.TempDir()
	write(t, other, map[string]string{"keep": "k"})
	if err := Write(other, nil); err == nil {
		t.Error("wrote into a directory hecl did not create")
	}
}
