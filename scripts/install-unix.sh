#!/bin/sh
# Linux installer. macOS uses install.sh, whose launchd flow is unchanged.
# Read the whole install body before changing anything when piped to sh.
{
set -eu
unset CDPATH
umask 077

# The release packager fills this in. Source checkouts take an explicit tag.
packaged_version=

usage() {
    echo 'Usage: install-unix.sh [vMAJOR.MINOR.PATCH] [--with skills,mcp] [--bin-dir DIR] [--home DIR] [--archive-dir DIR]'
}

fail() {
    printf 'Sagitta install: %s\n' "$*" >&2
    exit 1
}

version=$packaged_version
case ${1:-} in
    -h|--help) usage; exit 0 ;;
    ''|-*) ;;
    *) version=$1; shift ;;
esac
bin_dir=$HOME/.local/bin
data_dir=
archive_dir=
add_skills=0
add_mcp=0
while [ "$#" -gt 0 ]; do
    [ "$#" -ge 2 ] && [ -n "$2" ] || fail "missing value for $1"
    case $1 in
        --bin-dir) bin_dir=$2 ;;
        --home) data_dir=$2 ;;
        --archive-dir) archive_dir=$2 ;;
        --with)
            case $2 in
                skills) add_skills=1 ;;
                mcp) add_mcp=1 ;;
                skills,mcp|mcp,skills) add_skills=1; add_mcp=1 ;;
                *) fail 'supported --with components are skills and mcp' ;;
            esac
            ;;
        *) fail "unknown option $1" ;;
    esac
    shift 2
done

if ! printf '%s\n' "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
    fail 'provide a release tag in the form vMAJOR.MINOR.PATCH, or use the packaged installer'
fi

claude_cli=
codex_cli=
if [ "$add_skills" -eq 1 ] || [ "$add_mcp" -eq 1 ]; then
    claude_cli=$(command -v claude || :)
    codex_cli=$(command -v codex || :)
    [ -n "$claude_cli" ] || [ -n "$codex_cli" ] ||
        fail 'install Claude Code or Codex and put it on PATH before requesting agent components'
fi

[ "$(uname -s)" = Linux ] || fail 'the Unix installer requires Linux; use install.sh on macOS or install.ps1 on Windows'
case $(uname -m) in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) fail 'unsupported Linux architecture' ;;
esac
archive=sagitta-$version-linux-$arch.tar.gz

sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    elif command -v python3 >/dev/null 2>&1; then
        python3 -c 'import hashlib,sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$1"
    else
        fail 'no SHA-256 tool available (sha256sum, shasum or python3)'
    fi
}

# Keep the working files on the same filesystem as the executable so the
# replacement and any restore can use an atomic rename.
mkdir -p -- "$bin_dir"
bin_dir=$(cd -- "$bin_dir" && pwd -P)
executable=$bin_dir/sagitta
[ ! -d "$executable" ] || fail "$executable is a directory"
work=$(mktemp -d "$bin_dir/.sagitta-install.XXXXXX")
installed=0
cleanup() {
    status=$?
    trap - EXIT
    restore_error=0
    if [ "$status" -ne 0 ] && [ "$installed" -eq 1 ]; then
        if [ -e "$work/old-sagitta" ] || [ -L "$work/old-sagitta" ]; then
            mv -f "$work/old-sagitta" "$executable" || restore_error=1
        else
            rm -f "$executable" || restore_error=1
        fi
    fi
    if [ "$restore_error" -eq 0 ]; then
        rm -rf "$work"
    else
        printf 'Could not fully restore the previous install. Backups are in %s.\n' "$work" >&2
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [ -n "$archive_dir" ]; then
    cp -- "$archive_dir/$archive" "$archive_dir/SHA256SUMS" "$work/"
else
    url=https://github.com/tangcent/sagitta/releases/download/$version
    for asset in "$archive" SHA256SUMS; do
        if command -v curl >/dev/null 2>&1; then
            curl -fsSL --proto '=https' --proto-redir '=https' --output "$work/$asset" "$url/$asset"
        elif command -v wget >/dev/null 2>&1; then
            wget -q -O "$work/$asset" "$url/$asset"
        else
            fail 'curl or wget is required to download a release'
        fi
    done
fi
checksum=$(awk -v name="$archive" '$2 == name { print $1 }' "$work/SHA256SUMS")
case $checksum in
    ''|*[!0-9a-f]*) fail "invalid or missing checksum for $archive" ;;
esac
[ "${#checksum}" -eq 64 ] || fail "invalid checksum for $archive"
[ "$(sha256_file "$work/$archive")" = "$checksum" ] || fail "checksum verification failed for $archive"

tar -xzOf "$work/$archive" sagitta > "$work/sagitta"
[ -s "$work/sagitta" ] || fail 'archive has no Sagitta executable'
chmod 755 "$work/sagitta"
"$work/sagitta" help >/dev/null

data_dir=${data_dir:-${SAGITTA_HOME:-"${XDG_DATA_HOME:-$HOME/.local/share}/sagitta"}}
case $data_dir in
    /*) ;;
    *) data_dir=$PWD/$data_dir ;;
esac

if [ -e "$executable" ] || [ -L "$executable" ]; then
    cp -pP "$executable" "$work/old-sagitta"
fi
installed=1
mv -f "$work/sagitta" "$executable"
# A failure configuring an optional component must leave the base installed.
installed=0
printf 'Sagitta %s installed at %s.\n' "$version" "$executable"

if [ -n "$claude_cli" ] && [ "$add_skills" -eq 1 ]; then
    "$executable" install skills --dir "${CLAUDE_CONFIG_DIR:-$HOME/.claude}/skills" ||
        fail 'could not install the Claude Code skill'
fi
if [ -n "$codex_cli" ] && [ "$add_skills" -eq 1 ]; then
    "$executable" install skills --dir "$HOME/.agents/skills" ||
        fail 'could not install the Codex skill'
fi

if [ -n "$claude_cli" ] && [ "$add_mcp" -eq 1 ]; then
    claude_config=$HOME/.claude.json
    if [ -n "${CLAUDE_CONFIG_DIR:-}" ]; then
        claude_config=$CLAUDE_CONFIG_DIR/.claude.json
    fi
    if [ -f "$claude_config" ] && grep -q '"sagitta"' "$claude_config" 2>/dev/null; then
        printf 'Claude Code already has a Sagitta MCP registration.\n'
    else
        (cd "$HOME" && "$claude_cli" mcp add --scope user sagitta -- "$executable" --home "$data_dir" mcp) ||
            fail 'could not register the Claude Code MCP server'
    fi
fi
if [ -n "$codex_cli" ] && [ "$add_mcp" -eq 1 ]; then
    if (cd "$HOME" && "$codex_cli" mcp get sagitta) >/dev/null 2>&1; then
        printf 'Codex already has a Sagitta MCP registration.\n'
    else
        (cd "$HOME" && "$codex_cli" mcp add sagitta -- "$executable" --home "$data_dir" mcp) ||
            fail 'could not register the Codex MCP server'
    fi
fi

case ":$PATH:" in
    *":$bin_dir:"*) ;;
    *) printf 'Add %s to your PATH to run sagitta by name.\n' "$bin_dir" ;;
esac

printf '\nTo run the background service, register the systemd user unit:\n'
printf '  %s --home %s service install\n' "$executable" "$data_dir"
printf 'Then check it with: sagitta service status\n'
}
