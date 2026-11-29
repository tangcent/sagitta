#!/bin/sh
# Read the whole install body before changing anything when piped to sh.
{
set -eu
unset CDPATH
umask 077

# The release packager fills this in. Source checkouts take an explicit tag.
packaged_version=

usage() {
    echo 'Usage: install.sh [vMAJOR.MINOR.PATCH] [--with skills,mcp] [--bin-dir DIR] [--home DIR] [--archive-dir DIR]'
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

[ "$(uname -s)" = Darwin ] || fail 'the release installer requires macOS'
[ "$(id -u)" -ne 0 ] || fail 'run the installer as your macOS user, without sudo'
if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || :)" = 1 ]; then
    arch=arm64
else
    case $(uname -m) in
        arm64) arch=arm64 ;;
        x86_64) arch=amd64 ;;
        *) fail 'unsupported Mac architecture' ;;
    esac
fi
archive=sagitta-$version-darwin-$arch.tar.gz
label=dev.sagitta.service
domain=gui/$(id -u)
plist=$HOME/Library/LaunchAgents/$label.plist

# Keep the working files on the same filesystem as the executable so the
# replacement and any restore can use an atomic rename.
mkdir -p -- "$bin_dir"
bin_dir=$(cd -- "$bin_dir" && pwd -P)
executable=$bin_dir/sagitta
[ ! -d "$executable" ] || fail "$executable is a directory"
work=$(mktemp -d "$bin_dir/.sagitta-install.XXXXXX")
installed=0
service_changed=0
agent_was_loaded=0
locked=0
lock=${plist%.plist}.install-lock
cleanup() {
    status=$?
    trap - EXIT
    restore_error=0
    if [ "$status" -ne 0 ] && [ "$installed" -eq 1 ]; then
        if [ "$service_changed" -eq 1 ]; then
            launchctl bootout "$domain/$label" >/dev/null 2>&1 || :
        fi
        if [ -e "$work/old-sagitta" ] || [ -L "$work/old-sagitta" ]; then
            mv -f "$work/old-sagitta" "$executable" || restore_error=1
        else
            rm -f "$executable" || restore_error=1
        fi
        if [ "$service_changed" -eq 1 ]; then
            if [ -f "$work/old.plist" ]; then
                if cp -p "$work/old.plist" "$plist"; then
                    if [ "$agent_was_loaded" -eq 1 ]; then
                        launchctl bootstrap "$domain" "$plist" || restore_error=1
                    fi
                else
                    restore_error=1
                fi
            else
                rm -f "$plist" || restore_error=1
            fi
        fi
    fi
    if [ "$locked" -eq 1 ]; then
        rmdir "$lock" || :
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
        curl -fsSL --proto '=https' --proto-redir '=https' --output "$work/$asset" "$url/$asset"
    done
fi
checksum=$(awk -v name="$archive" '$2 == name { print $1 }' "$work/SHA256SUMS")
case $checksum in
    ''|*[!0-9a-f]*) fail "invalid or missing checksum for $archive" ;;
esac
[ "${#checksum}" -eq 64 ] || fail "invalid checksum for $archive"
(
    cd "$work"
    printf '%s  %s\n' "$checksum" "$archive" | shasum -a 256 -c -
) || fail "checksum verification failed for $archive"
tar -xzOf "$work/$archive" sagitta > "$work/sagitta"
[ -s "$work/sagitta" ] || fail 'archive has no Sagitta executable'
chmod 755 "$work/sagitta"
"$work/sagitta" help >/dev/null

mkdir -p "$(dirname "$plist")"
mkdir "$lock" 2>/dev/null || fail "another installation is using $lock"
locked=1

# Use the data home and provider selected by an existing Sagitta launch agent
# on upgrade. This also covers upgrades from a source-built binary.
model=config
if [ -f "$plist" ]; then
    cp -p "$plist" "$work/old.plist"
    old_home=$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:3' "$plist" 2>/dev/null || :)
    old_option=$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:2' "$plist" 2>/dev/null || :)
    if [ "$old_option" = --home ] && [ -n "$old_home" ]; then
        data_dir=${data_dir:-$old_home}
    fi
    old_option=$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:4' "$plist" 2>/dev/null || :)
    if [ "$old_option" = --model ]; then
        model=$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:5' "$plist")
    fi
fi
data_dir=${data_dir:-${SAGITTA_HOME:-"$HOME/Library/Application Support/Sagitta"}}
case $data_dir in
    /*) ;;
    *) data_dir=$PWD/$data_dir ;;
esac
if launchctl print "$domain/$label" >/dev/null 2>&1; then
    agent_was_loaded=1
fi
if [ -e "$executable" ] || [ -L "$executable" ]; then
    cp -pP "$executable" "$work/old-sagitta"
fi
installed=1
mv -f "$work/sagitta" "$executable"
service_changed=1
"$executable" --home "$data_dir" service install --model "$model"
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
    # Read only the registration key. Claude's own mcp get health-checks
    # configured servers, which an installer does not need to start.
    claude_config=$HOME/.claude.json
    if [ -n "${CLAUDE_CONFIG_DIR:-}" ]; then
        claude_config=$CLAUDE_CONFIG_DIR/.claude.json
    fi
    if /usr/bin/plutil -extract mcpServers.sagitta json -o /dev/null "$claude_config" 2>/dev/null; then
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
}
