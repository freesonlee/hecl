# hecl

Write OpenTofu / Terraform as Helm-templated YAML, meant mainly for coding agents.

```sh
hecl build    infra -o out -f prod.tfvars   # *.tf.yaml + *.tf -> out/
hecl validate infra -f prod.tfvars          # check only
hecl schema   azurerm_storage_account infra # arguments and blocks
hecl skill install                          # teach your agent the language
```

One binary with Helm's template engine built in. It needs `tofu` or `terraform`
to download provider schemas and to run the result.

- Language reference: [skill/hecl/reference/language.md](skill/hecl/reference/language.md)
- Agent skill: [skill/hecl/SKILL.md](skill/hecl/SKILL.md)
- Example: `hecl build examples/basic -o /tmp/out && cd /tmp/out/app && tofu init && tofu apply`

## Install

```sh
sh skill/hecl/scripts/install.sh            # from this checkout (needs Go)
```

Or with Go alone:

```sh
go install github.com/freesonlee/hecl/cmd/hecl@latest && hecl skill install
```

From a release archive, unpack it and run `sh install.sh`. To make the archives:
`scripts/release.sh 0.1.0` (writes `dist/`).

| Platform | Archive suffix |
| --- | --- |
| macOS, Apple Silicon | `darwin-arm64.tar.gz` |
| macOS, Intel | `darwin-amd64.tar.gz` |
| Linux, x86-64 | `linux-amd64.tar.gz` |
| Linux, ARM64 | `linux-arm64.tar.gz` |
| Windows, x86-64 | `windows-amd64.zip` |

The macOS binaries are not notarized. If you downloaded an archive with a browser
and macOS refuses to run `hecl`, run `xattr -d com.apple.quarantine hecl` in the
unpacked folder before `sh install.sh`.

## Develop

```sh
go test ./...
go build -o bin/hecl ./cmd/hecl
```

## Coming from the helm + convert.js pipeline

- No `gen_*.tf` in the source tree: everything goes to the `-o` directory.
- Modules no longer see the root's values. Declare and pass what they read.
- `typeOf` gives exactly the referenced type; use `elementTypeOf` for one element.
- A key written twice is an error instead of the last one winning.
- `.Values` comes from the root module's tfvars and `-f` files, with whole
  variables replaced rather than deep-merged.
- `.vscode/selected-tfvars.json` and `main.stacks.yaml` are not read.

## License

[MIT](LICENSE)
