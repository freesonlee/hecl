package lang

import (
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

func TestString(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:                             `"plain"`,
		`say "hi" \ there`:                  `"say \"hi\" \\ there"`,
		`${var.a}`:                          `var.a`,
		`${merge(var.a, {k = "}"})}`:        `merge(var.a, {k = "}"})`,
		`${var.a}-${var.b}`:                 `"${var.a}-${var.b}"`,
		`${resource.x.y.id}`:                `x.y.id`,
		`/a/${resource.x.y.id}`:             `"/a/${x.y.id}"`,
		`${var.resource.id}`:                `var.resource.id`,
		`${lower("A")}-x`:                   `"${lower("A")}-x"`,
		`$${HOME} is "literal"`:             `"$${HOME} is \"literal\""`,
		"two\nlines":                        `"two\nlines"`,
		"two\nlines \"q\" ${var.a}\n":       "<<EOT\ntwo\nlines \"q\" ${var.a}\nEOT",
		"EOT\n":                             "<<EOT1\nEOT\nEOT1",
		`100% {done}`:                       `"100% {done}"`,
		`https://x/%{ if true }y%{ endif }`: `"https://x/%{ if true }y%{ endif }"`,
	} {
		got, err := String(in)
		if err != nil || got != want {
			t.Errorf("String(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`${var.a`, `${var.a +}`, `x ${ } y`} {
		if got, err := String(in); err == nil {
			t.Errorf("String(%q) = %q, want an error", in, got)
		}
	}
}

type fake struct{}

func (fake) Block(kind, typ, provider string) (*Block, error) {
	return &Block{
		Attrs:    map[string]Kind{"name": Value, "tags": Value, "enabled": Value},
		ReadOnly: map[string]bool{"fqdn": true},
		Blocks: map[string]*Nested{
			"identity": block(attrs(map[string]Kind{"type": Value})),
			"rule":     block(attrs(map[string]Kind{"port": Value})),
		},
	}, nil
}

func emit(t *testing.T, src string) (string, string) {
	t.Helper()
	docs, err := Parse([]byte(src))
	if err != nil {
		return "", err.Error()
	}
	out, errs := (&Emitter{Schemas: fake{}}).Emit(docs)
	var msgs []string
	for _, e := range errs {
		msgs = append(msgs, e.Error())
	}
	if len(errs) == 0 {
		if _, diags := hclsyntax.ParseConfig([]byte(out), "t.tf", hcl.InitialPos); diags.HasErrors() {
			t.Fatalf("invalid HCL: %v\n%s", diags, out)
		}
	}
	return out, strings.Join(msgs, "\n")
}

func TestEmit(t *testing.T) {
	out, errs := emit(t, `
resource.x_thing.a:
  name: null
  tags:
    m3.com/x: "1"
  identity: {type: SystemAssigned}
  rule:
    - port: 1
    - port: 2
  lifecycle:
    ignore_changes: [name, 'tags["a"]']
  depends_on: ["${resource.x_thing.b}"]
  dynamic:
    rule:
      for_each: ${var.ports}
      content: {port: "${rule.value}"}
  _merge:
    identity: {type: UserAssigned}
locals.list: [a, b]
variable.v: {type: "map(object({a = string}))", default: {}}
provider.x:
  - {alias: a}
  - {alias: b}
moved.x_thing.old: ${x_thing.new}
terraform:
  backend: {azurerm: {}}
  required_providers:
    x: {source: a/x, version: "~> 1"}
`)
	if errs != "" {
		t.Fatal(errs)
	}
	for _, want := range []string{
		`resource "x_thing" "a" {`, "name = null", `"m3.com/x" = "1"`,
		"identity {\ntype = \"UserAssigned\"", "rule {\nport = 1\n}\nrule {\nport = 2",
		`tags["a"],`, "depends_on = [\nx_thing.b,", `dynamic "rule" {`, "content {\nport = rule.value",
		"locals {\nlist = [", "type = map(object({a = string}))", "default = {}",
		`backend "azurerm" {`, "required_providers {\nx = {", "from = x_thing.old",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n := strings.Count(out, `provider "x" {`); n != 2 {
		t.Errorf("want two providers, got %d", n)
	}
}

func TestEmitErrors(t *testing.T) {
	for src, want := range map[string]string{
		"resource.x_thing.a: {nmae: q}":              `did you mean "name"`,
		"resource.x_thing.a: {fqdn: q}":              "read-only",
		"resource.x_thing.a: {identity: '${var.i}'}": "is a block",
		"resource.x_thing.a: {name: a, name: b}":     "duplicate key",
		"resources.x_thing.a: {}":                    "unknown top-level key",
		"resource.x_thing: {}":                       "resource.<type>.<name>",
		"a: {{":                                      "YAML",
	} {
		if _, errs := emit(t, src); !strings.Contains(errs, want) {
			t.Errorf("%q: got %q, want %q", src, errs, want)
		}
	}
}
