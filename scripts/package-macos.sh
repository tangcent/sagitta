#!/bin/sh
set -eu
unset CDPATH

if [ "$#" -ne 2 ]; then
    echo 'Usage: scripts/package-macos.sh vMAJOR.MINOR.PATCH OUTPUT_DIR' >&2
    exit 2
fi
version=$1
if ! printf '%s\n' "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
    echo 'Release version must have the form vMAJOR.MINOR.PATCH.' >&2
    exit 2
fi

mkdir -p "$2"
out=$(cd "$2" && pwd -P)
repo=$(cd "$(dirname "$0")/.." && pwd -P)
build=$(mktemp -d "$out/.sagitta-build.XXXXXX")
trap 'rm -rf "$build"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$repo"

for arch in arm64 amd64; do
    CGO_ENABLED=0 GOOS=darwin GOARCH=$arch go build -trimpath \
        -ldflags "-X main.version=$version" -o "$build/sagitta" ./cmd/sagitta
    COPYFILE_DISABLE=1 tar -C "$build" -czf "$build/sagitta-$version-darwin-$arch.tar.gz" sagitta
done
sed "s/^packaged_version=$/packaged_version=$version/" "$repo/scripts/install.sh" > "$build/install.sh"
chmod +x "$build/install.sh"
(
    cd "$build"
    shasum -a 256 "sagitta-$version-darwin-arm64.tar.gz" "sagitta-$version-darwin-amd64.tar.gz" > SHA256SUMS
)
for asset in "sagitta-$version-darwin-arm64.tar.gz" "sagitta-$version-darwin-amd64.tar.gz" install.sh SHA256SUMS; do
    mv -f "$build/$asset" "$out/$asset"
done
