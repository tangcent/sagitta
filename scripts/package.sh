#!/bin/sh
# Build release archives for one platform (or all of them) and a matching
# SHA256SUMS file. Archives contain only the Sagitta executable; the installer
# scripts are shipped as separate release assets.
set -eu
unset CDPATH

usage() {
    echo 'Usage: scripts/package.sh VERSION OUTPUT_DIR [--os darwin|linux|windows|all]' >&2
}

fail() {
    printf 'Sagitta package: %s\n' "$*" >&2
    exit 1
}

version=
out=
target=
while [ "$#" -gt 0 ]; do
    case $1 in
        -h|--help) usage; exit 0 ;;
        --os)
            [ "$#" -ge 2 ] || fail "missing value for $1"
            target=$2
            shift 2
            ;;
        -*) fail "unknown option $1" ;;
        *)
            if [ -z "$version" ]; then
                version=$1
            elif [ -z "$out" ]; then
                out=$1
            else
                fail "unexpected argument $1"
            fi
            shift
            ;;
    esac
done

[ -n "$version" ] && [ -n "$out" ] || { usage; exit 2; }
printf '%s\n' "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' ||
    fail 'release version must have the form vMAJOR.MINOR.PATCH'

case $target in
    darwin|linux|windows|all) ;;
    '')
        # Without --os, build for the host platform.
        case $(uname -s) in
            Darwin) target=darwin ;;
            Linux) target=linux ;;
            MINGW*|MSYS*|CYGWIN*) target=windows ;;
            *) fail 'cannot detect the host OS; pass --os explicitly' ;;
        esac
        ;;
    *) fail "unsupported --os value: $target" ;;
esac

mkdir -p "$out"
out=$(cd "$out" && pwd -P)
repo=$(cd "$(dirname "$0")/.." && pwd -P)
build=$(mktemp -d "$out/.sagitta-build.XXXXXX")
trap 'rm -rf "$build"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$repo"

sha256_file() {
    # Keep the SHA256SUMS format identical to the existing installer:
    # lowercase hex, two spaces, then the bare file name.
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    elif command -v powershell >/dev/null 2>&1; then
        powershell -NoProfile -Command \
            "(Get-FileHash -Algorithm SHA256 -LiteralPath '$1').Hash.ToLower()" | tr -d '\r\n'
    elif command -v python3 >/dev/null 2>&1; then
        python3 -c 'import hashlib,sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$1"
    else
        fail 'no SHA-256 tool available (sha256sum, shasum, powershell or python3)'
    fi
}

make_zip() {
    archive=$1
    entry=$2
    if command -v zip >/dev/null 2>&1; then
        (cd "$build" && zip -q -X "$archive" "$entry")
    elif command -v python3 >/dev/null 2>&1; then
        (cd "$build" && python3 -c \
            'import sys, zipfile; z = zipfile.ZipFile(sys.argv[1], "w", zipfile.ZIP_DEFLATED); z.write(sys.argv[2]); z.close()' \
            "$archive" "$entry")
    else
        fail 'zip or python3 is required to build Windows archives'
    fi
}

archives=

build_target() {
    os=$1
    shift
    for arch do
        binary=sagitta
        [ "$os" = windows ] && binary=sagitta.exe
        CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
            -ldflags "-X main.version=$version" -o "$build/$binary" ./cmd/sagitta
        if [ "$os" = windows ]; then
            archive="sagitta-$version-$os-$arch.zip"
            make_zip "$archive" "$binary"
        else
            archive="sagitta-$version-$os-$arch.tar.gz"
            # COPYFILE_DISABLE keeps macOS resource forks out of the archive.
            COPYFILE_DISABLE=1 tar -C "$build" -czf "$build/$archive" "$binary"
        fi
        rm -f "$build/$binary"
        archives="$archives $archive"
        printf 'built %s\n' "$archive"
    done
}

case $target in
    darwin) build_target darwin arm64 amd64 ;;
    linux) build_target linux amd64 arm64 ;;
    windows) build_target windows amd64 arm64 ;;
    all)
        build_target darwin arm64 amd64
        build_target linux amd64 arm64
        build_target windows amd64 arm64
        ;;
esac

: > "$build/SHA256SUMS"
for archive in $archives; do
    printf '%s  %s\n' "$(sha256_file "$build/$archive")" "$archive" >> "$build/SHA256SUMS"
done

for script in install.sh; do
    if [ -f "$repo/scripts/$script" ]; then
        # Bake the tag into the piped installer, as package-macos.sh did.
        sed "s/^packaged_version=$/packaged_version=$version/" "$repo/scripts/$script" > "$build/$script"
        chmod 755 "$build/$script"
    fi
done
if [ -f "$repo/scripts/install.ps1" ]; then
    sed "s/__PACKAGED_VERSION__/$version/" "$repo/scripts/install.ps1" > "$build/install.ps1"
    chmod 644 "$build/install.ps1"
fi

for asset in $archives SHA256SUMS; do
    mv -f "$build/$asset" "$out/$asset"
done
for script in install.sh install.ps1; do
    [ ! -f "$build/$script" ] || mv -f "$build/$script" "$out/$script"
done
cat "$out/SHA256SUMS"
