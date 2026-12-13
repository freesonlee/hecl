#!/bin/sh
# Build release archives into dist/.  Usage: scripts/release.sh VERSION
set -eu
v=${1:?usage: scripts/release.sh VERSION}
cd "$(dirname "$0")/.."
go test ./...
rm -rf dist
mkdir dist
for p in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
    os=${p%/*} arch=${p#*/} name=hecl-$v-${p%/*}-${p#*/}
    exe=hecl
    [ "$os" = windows ] && exe=hecl.exe
    mkdir "dist/$name"
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$v" -o "dist/$name/$exe" ./cmd/hecl
    cp README.md LICENSE "dist/$name/"
    if [ "$os" = windows ]; then
        (cd dist && zip -qr "$name.zip" "$name")
    else
        cp skill/hecl/scripts/install.sh "dist/$name/"
        tar -czf "dist/$name.tar.gz" -C dist "$name"
    fi
    rm -rf "dist/$name"
done
(cd skill && zip -qr "../dist/hecl-skill-$v.zip" hecl)
# Stock macOS may only have shasum.
if command -v sha256sum >/dev/null; then sum=sha256sum; else sum="shasum -a 256"; fi
(cd dist && $sum hecl-* > SHA256SUMS)
ls -l dist
