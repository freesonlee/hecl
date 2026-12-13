---
name: hecl
description: Write and build OpenTofu / Terraform as Helm-templated YAML (*.tf.yaml) with the hecl CLI. Use when a project contains *.tf.yaml files, when asked to write infrastructure code as tf.yaml or with hecl, or to install hecl on a machine.
---

# hecl

`*.tf.yaml` files are Helm templates that render YAML; hecl turns that YAML into
`.tf` files that OpenTofu or Terraform runs.

## Set up (only if `hecl version` fails)

Run `sh scripts/install.sh` from this skill's directory. It installs from, in
order: a `hecl` binary beside the script (as in a release archive), a source
checkout in `$HECL_SRC`, or a release archive at `$HECL_RELEASE_URL`. If none is
available, ask the user where to get hecl; do not guess a download address.

hecl also needs `tofu` or `terraform` on PATH to download provider schemas and
to plan and apply. Ask before installing either one.

## Work loop

1. Read [reference/language.md](reference/language.md) before writing your first
   `.tf.yaml` in a session.
2. Look up arguments instead of recalling them:
   `hecl schema azurerm_storage_account SRC` (add `--data` for data sources).
3. Edit `.tf.yaml`, `.tf` or `.tfvars` files in the source tree. Never edit the
   output directory.
4. `hecl validate SRC -f env.tfvars` until it passes. Fix every warning or say
   why it is expected. Repeat for each environment's variable files.
5. `hecl build SRC -o OUT -f env.tfvars`, then in each root module under OUT:
   `tofu init && tofu validate` (or `terraform`). Pass the same variable files
   to `plan` and `apply`.

Do not run `apply` or `destroy` unless the user asked for it.

## Rules that cause most mistakes

- `${...}` is HCL, `{{ }}` is Helm and runs at build time.
- `.Values.x` is the value `var.x` will have. Inside a module that means only
  that module's variables: pass everything it needs as arguments.
- Blocks and arguments are both YAML mappings; the provider schema decides which.
  Repeat a block by giving it a list, never by repeating the key.
- A failed build writes nothing and leaves the previous output in place, so
  always check the exit status before planning.
