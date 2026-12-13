# The .tf.yaml language

## Files

| Source | Result |
|---|---|
| `x.tf.yaml` | `x.tf` (`x.gen.tf` if a hand-written `x.tf` exists); nothing if it renders empty |
| `_*.tpl` | Helm helpers, visible to that directory and everything below it |
| `*.tf`, `*.tofu`, `*.tf.json`, `*.tfvars`, `*.tfvars.json`, `*.hcl`, `*.tftpl`, `.terraform.lock.hcl` | copied unchanged |
| anything else | not copied, unless matched by `--include 'GLOB'` |
| directories under `modules/` containing `.tf.yaml` | built only where a module block uses them |

A `{{ define }}` inside a `.tf.yaml` is visible to the other files of the same directory.

## Top-level keys

One key per block. Order is kept.

```yaml
resource.<type>.<name>: {...}
data.<type>.<name>: {...}
ephemeral.<type>.<name>: {...}
module.<name>: {source: ./modules/x, ...}
variable.<name>: {type: string, default: a}
output.<name>: {value: ..., sensitive: true}
locals.<name>: <value>          # or  locals: {a: 1, b: 2}
provider.<name>: {...}          # a list gives several (aliases)
terraform: {required_version: ..., required_providers: {...}, backend: {azurerm: {...}}}
moved.<old.address>: <new.address>
import: {to: aws_s3_bucket.a, id: name}      # or a list
removed: {from: aws_s3_bucket.a, lifecycle: {destroy: false}}
check.<name>: {data: {...}, assert: [{condition: ..., error_message: ...}]}
```

## Values and expressions

| YAML | HCL |
|---|---|
| `a: text` | `a = "text"` (quotes, backslashes and newlines are escaped) |
| `a: ${var.x}` | `a = var.x` (the whole string is one `${}`) |
| `a: "p-${var.x}"` | `a = "p-${var.x}"` (a string template) |
| `a: $${HOME}` | a literal `${HOME}`; needed for shell variables in scripts |
| `a: 3`, `a: true`, `a: null` | `a = 3`, `a = true`, `a = null` |
| `a: {k: v}` as an argument | `a = { k = "v" }` |
| `$a: "[for x in var.y : x.id]"` | `a = [for x in var.y : x.id]` (the `$key` form takes raw HCL) |
| multi-line string ending in a newline (`\|`) | heredoc |

- Quote YAML values that contain `: ` or ` #`, or that start with `{`, `[`, `*` or `&`,
  and `${}` inside `[...]` flow lists.
- `resource.` is dropped from references: `${resource.aws_vpc.a.id}` is `aws_vpc.a.id`.
- Where HCL expects a reference (`depends_on`, `ignore_changes`, `replace_triggered_by`,
  `provider`, `providers`, `moved`, `import.to`, variable `type`), `${}` is optional.
  `ignore_changes: all` is allowed.

## Blocks

The provider schema decides whether a key is a block or an argument. Unknown and
read-only keys are errors.

```yaml
resource.azurerm_linux_web_app.app:
  name: app
  identity: {type: SystemAssigned}          # block
  app_settings: {A: "1"}                    # argument
  ip_restriction:                           # a list repeats a block
    - {name: a, ip_address: 10.0.0.0/8}
  dynamic:                                  # blocks built at apply time
    connection_string:
      for_each: ${var.connections}
      content: {name: "${connection_string.key}", type: Custom, value: "${connection_string.value}"}
  lifecycle:
    ignore_changes: [tags]
    precondition: {condition: "${var.ok}", error_message: not ok}
  provisioner:
    local-exec: {command: echo hi}
```

`_merge` deep-merges a mapping into its surrounding mapping (lists of mappings
merge by position), which is how to override part of a `toYaml` result:

```yaml
resource.aws_instance.a:
  {{- .Values.instance | toYaml | nindent 2 }}
  _merge:
    tags: {team: core}
```

Writing the same key twice is an error. Use `_merge`, or `omit` the key from the values.

## .Values

`.Values.x` is what `var.x` will be.

- **Root module:** variable defaults, replaced by `terraform.tfvars`, then
  `*.auto.tfvars`, then each `-f` file in order. A later file replaces a whole
  variable; maps are not merged. Values are type-checked. Defaults inside
  `optional(type, default)` are not filled in.
- **Module:** its variable defaults, replaced by the module block's arguments.
  Nothing is inherited. `${var.x}` arguments carry the value; arguments only
  known at apply time are seen as the `${...}` text.
- A variable with a default must be declared in a `.tf` or `variables*.tf.yaml`
  file. Reading a `.Values` name that is neither declared nor set is an error.
- Numbers are floats, as in Helm: write `{{ int .Values.n }}` or `eq (int .Values.n) 3`.
- Missing keys inside a value render as nothing. Use `required` or `fail` for
  values that must exist.

All Helm template functions work (`include`, `toYaml`, `nindent`, `required`,
`fail`, Sprig). `.Files` and `lookup` are not available.

## Modules

```yaml
{{- range $region, $cfg := .Values.regions }}
module.region_{{ $region }}:
  source: ./modules/region
  location: {{ $region }}
  settings: ${var.regions.{{ $region }}}
{{- end }}
```

Each module block whose source holds `.tf.yaml` files is rendered separately into
`gen_modules/<name>/`, so templates can differ per instance. With `count` or
`for_each` there is one rendering, and `each.*` is unknown to templates: generate
one block per instance with `range` when templates depend on it.

## Variable types copied from elsewhere

```yaml
variable.cluster:
  elementTypeOf: ${rootVar.clusters}       # element of a map, list or set
  default: ${null}
variable.network:
  typeOf: ${parentVar.platform.network}    # exactly that type; fields by name
```

`rootVar` is the root module's variables, `parentVar` those of the calling module.

## Output and schemas

- `hecl build SRC -o OUT` mirrors SRC into OUT. It only replaces or deletes files
  it wrote earlier, so state files and `.terraform/` survive. OUT must be empty or
  a previous hecl output, and must not contain SRC.
- Any error means nothing is written. Errors quote the rendered YAML;
  `--emit-yaml` saves it next to each `.tf`.
- Provider schemas are cached per user in `$HECL_CACHE_DIR` (default: the user
  cache directory, `~/.cache/hecl` on Linux). The version comes from
  `.terraform.lock.hcl`, otherwise the newest cached one that satisfies the
  constraint, otherwise a download. Delete `schemas/` to refresh.
- Engine: `--engine`, `$HECL_ENGINE`, else detected from `.opentofu-version`,
  `.terraform-version`, `*.tofu` files or lock files, else `tofu`, else `terraform`.
