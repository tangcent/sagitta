#!/bin/sh
# Verify release archive layout and checksums without downloading anything.
set -eu
unset CDPATH

usage() {
    echo 'Usage: scripts/test-package.sh VERSION ASSET_DIR [darwin|linux|windows|all]' >&2
}

fail() {
    printf 'Sagitta package test: %s\n' "$*" >&2
    exit 1
}

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
    usage
    exit 2
fi
version=$1
assets=$(cd "$2" && pwd -P)
target=${3:-all}
case $target in
    darwin|linux|windows|all) ;;
    *) fail "unsupported platform: $target" ;;
esac
command -v python3 >/dev/null 2>&1 || fail 'python3 is required to inspect archives'
sums=$assets/SHA256SUMS
[ -f "$sums" ] || fail 'SHA256SUMS is missing'

sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    elif command -v powershell >/dev/null 2>&1; then
        powershell -NoProfile -Command \
            "(Get-FileHash -Algorithm SHA256 -LiteralPath '$1').Hash.ToLower()" | tr -d '\r\n'
    else
        python3 -c 'import hashlib,sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$1"
    fi
}

check_archive() {
    os=$1
    arch=$2
    if [ "$os" = windows ]; then
        entry=sagitta.exe
        archive="sagitta-$version-$os-$arch.zip"
        want_magic=4d5a
    else
        entry=sagitta
        archive="sagitta-$version-$os-$arch.tar.gz"
        if [ "$os" = linux ]; then
            want_magic=7f454c46
        else
            want_magic=macho
        fi
    fi
    path=$assets/$archive
    [ -s "$path" ] || fail "missing or empty archive $archive"

    members=$(python3 - "$path" <<'PY'
import sys
import tarfile
import zipfile
p = sys.argv[1]
if p.endswith('.zip'):
    with zipfile.ZipFile(p) as z:
        names = z.namelist()
else:
    with tarfile.open(p, 'r:gz') as t:
        names = [m.name for m in t.getmembers()]
for name in names:
    print(name)
PY
)
    [ "$members" = "$entry" ] || fail "unexpected members in $archive: $members"

    magic=$(python3 - "$path" "$entry" <<'PY'
import sys
import tarfile
import zipfile
p, entry = sys.argv[1], sys.argv[2]
if p.endswith('.zip'):
    with zipfile.ZipFile(p) as z:
        prefix = z.read(entry)[:4]
else:
    with tarfile.open(p, 'r:gz') as t:
        prefix = t.extractfile(entry).read(4)
print(prefix.hex())
PY
)
    case $want_magic in
        macho)
            case $magic in
                feedface|feedfacf|cefaedfe|cffaedfe|cafebabe|bebafeca) ;;
                *) fail "$archive does not contain a Mach-O executable ($magic)" ;;
            esac
            ;;
        *)
            printf '%s' "$magic" | grep -q "^$want_magic" ||
                fail "$archive does not contain the expected executable ($magic)"
            ;;
    esac

    expected=$(awk -v name="$archive" '$2 == name { print $1 }' "$sums")
    case $expected in
        ''|*[!0-9a-f]*) fail "invalid or missing checksum for $archive" ;;
    esac
    [ "${#expected}" -eq 64 ] || fail "invalid checksum for $archive"
    [ "$(sha256_file "$path")" = "$expected" ] || fail "checksum mismatch for $archive"
    printf 'ok %s\n' "$archive"
}

case $target in
    darwin|all)
        check_archive darwin arm64
        check_archive darwin amd64
        ;;
esac
case $target in
    linux|all)
        check_archive linux amd64
        check_archive linux arm64
        ;;
esac
case $target in
    windows|all)
        check_archive windows amd64
        check_archive windows arm64
        ;;
esac

# Every SHA256SUMS line must be well formed and refer to a file that matches.
while IFS= read -r line; do
    [ -n "$line" ] || continue
    printf '%s\n' "$line" | grep -Eq '^[0-9a-f]{64}  [^[:space:]]+$' ||
        fail "malformed SHA256SUMS line: $line"
    hash=$(printf '%s\n' "$line" | awk '{print $1}')
    name=$(printf '%s\n' "$line" | awk '{print $2}')
    [ -s "$assets/$name" ] || fail "SHA256SUMS references missing file $name"
    [ "$(sha256_file "$assets/$name")" = "$hash" ] || fail "checksum mismatch for $name"
done < "$sums"

# Every archive in the directory must be covered by a checksum entry.
for path in "$assets"/*.tar.gz "$assets"/*.zip; do
    [ -e "$path" ] || continue
    name=${path##*/}
    awk -v name="$name" '$2 == name { found = 1 } END { exit !found }' "$sums" ||
        fail "no SHA256SUMS entry for $name"
done

printf 'Package structure and checksums verified.\n'
