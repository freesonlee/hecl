#!/bin/sh
# Install hecl and its agent skill for the current user.
#   HECL_BIN_DIR      where the binary goes (default ~/.local/bin)
#   HECL_SRC          a source checkout to build from (needs Go)
#   HECL_RELEASE_URL  a release .tar.gz for this OS and CPU
set -eu

bin_dir=${HECL_BIN_DIR:-$HOME/.local/bin}
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

found=
[ -f "$here/hecl" ] && [ -x "$here/hecl" ] && found=$here/hecl

# A checkout that holds this script is also a source to build from.
src=${HECL_SRC:-}
if [ -z "$src" ] && [ -f "$here/../../../go.mod" ]; then src=$here/../../..; fi

mkdir -p "$bin_dir"
if [ -n "$found" ]; then
    cp "$found" "$tmp/hecl"
elif [ -n "$src" ]; then
    command -v go >/dev/null || { echo "Go is required to build hecl from source" >&2; exit 1; }
    (cd "$src" && go build -o "$tmp/hecl" ./cmd/hecl)
elif [ -n "${HECL_RELEASE_URL:-}" ]; then
    curl -fsSL "$HECL_RELEASE_URL" -o "$tmp/release.tar.gz"
    mkdir "$tmp/x"
    tar -xzf "$tmp/release.tar.gz" -C "$tmp/x"
    cp "$(find "$tmp/x" -type f -name hecl | head -n 1)" "$tmp/hecl"
else
    echo "Nothing to install from: set HECL_SRC or HECL_RELEASE_URL" >&2
    exit 1
fi
chmod 755 "$tmp/hecl"
mv "$tmp/hecl" "$bin_dir/hecl"

"$bin_dir/hecl" version
"$bin_dir/hecl" skill install
case ":$PATH:" in
    *":$bin_dir:"*) ;;
    *) echo "Add $bin_dir to your PATH." ;;
esac
command -v tofu >/dev/null || command -v terraform >/dev/null ||
    echo "Install OpenTofu or Terraform: hecl needs one to download provider schemas."
