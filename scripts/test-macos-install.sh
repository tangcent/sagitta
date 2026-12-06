#!/bin/sh
set -eu
unset CDPATH

if [ "$#" -ne 2 ]; then
    echo 'Usage: scripts/test-macos-install.sh VERSION ARCHIVE_DIR' >&2
    exit 2
fi
version=$1
assets=$(cd "$2" && pwd -P)
repo=$(cd "$(dirname "$0")/.." && pwd -P)
work=$(mktemp -d /tmp/sagitta-package.XXXXXX)
work=$(cd "$work" && pwd -P)
cleanup() {
    "$work/bin/launchctl" bootout "gui/$(id -u)/dev.sagitta.service" || :
    rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
unset SAGITTA_HOME SAGITTA_SOCKET CLAUDE_CONFIG_DIR
export HOME="$work/home"
export TEST_LAUNCHCTL="$work/launchctl"
export PATH="$work/bin:$PATH"
mkdir -p "$HOME" "$work/bin"
cat > "$work/bin/launchctl" <<'FAKE'
#!/bin/sh
set -eu
state=$TEST_LAUNCHCTL.loaded
case $1 in
    print) [ -f "$state" ] ;;
    bootout)
        if [ -f "$state" ]; then
            pid=$(sed -n '1p' "$state")
            socket=$(sed -n '2p' "$state")
            kill "$pid" 2>/dev/null || :
            for _ in 1 2 3 4 5; do
                [ -S "$socket" ] && kill -0 "$pid" 2>/dev/null || break
                sleep 1
            done
            rm -f "$state"
        fi
        ;;
    bootstrap)
        [ -s "$3" ]
        if [ -f "$TEST_LAUNCHCTL.failures" ]; then
            failures=$(cat "$TEST_LAUNCHCTL.failures")
            if [ "$failures" -gt 0 ]; then
                echo "$((failures - 1))" > "$TEST_LAUNCHCTL.failures"
                echo 'test bootstrap failure' >&2
                exit 1
            fi
        fi
        executable=$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:0' "$3")
        home=$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:3' "$3")
        model=$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:5' "$3" 2>/dev/null || printf '%s' config)
        (
            # bootstrap returns before the process starts, as launchd can.
            sleep 1
            exec "$executable" serve --home "$home" --model "$model"
        ) </dev/null >> "$home/logs/service.log" 2>&1 &
        printf '%s\n%s\n' "$!" "$home/sagitta.sock" > "$state"
        ;;
    *) exit 99 ;;
esac
FAKE
chmod +x "$work/bin/launchctl"

install() {
    sh "$assets/install.sh" "$version" --archive-dir "$assets" "$@"
}
installed=$HOME/.local/bin/sagitta
data=$work/'service data'
plist=$HOME/Library/LaunchAgents/dev.sagitta.service.plist
install_output=$(cat "$assets/install.sh" | sh -s -- --archive-dir "$assets" --home "$data" 2>&1)
printf '%s\n' "$install_output"
printf '%s\n' "$install_output" | grep -q '^Next steps:$'
printf '%s\n' "$install_output" | grep -q 'sagitta install web'
printf '%s\n' "$install_output" | grep -q 'sagitta service status'
[ -x "$installed" ]
[ -f "$TEST_LAUNCHCTL.loaded" ]
[ "$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:0' "$plist")" = "$(cd "$(dirname "$installed")" && pwd -P)/sagitta" ]
"$installed" --home "$data" task list >/dev/null

export TEST_SAGITTA_EXE="$installed" TEST_SAGITTA_DATA="$data"
cat > "$work/bin/agent" <<'FAKE'
#!/bin/sh
set -eu
test "$PWD" = "$HOME"
client=${0##*/}
case "$client:$*" in
    'codex:mcp get sagitta') [ -f "$HOME/.codex-registered" ]; exit ;;
    'claude:mcp add --scope user sagitta -- '*)
        shift 6
        [ ! -f "$HOME/.claude.json" ]
        printf '%s\n' '{"mcpServers":{"sagitta":{}}}' > "$HOME/.claude.json"
        ;;
    'codex:mcp add sagitta -- '*)
        shift 4
        [ ! -f "$HOME/.codex-registered" ]
        touch "$HOME/.codex-registered"
        ;;
    *) exit 99 ;;
esac
test "$#" -eq 4
test "$1" = "$TEST_SAGITTA_EXE"
test "$2" = --home
test "$3" = "$TEST_SAGITTA_DATA"
test "$4" = mcp
FAKE
chmod +x "$work/bin/agent"
ln -s agent "$work/bin/claude"
ln -s agent "$work/bin/codex"
install_from_pipe() {
    # Match the README: the packaged script supplies its own release tag.
    cat "$assets/install.sh" | sh -s -- --archive-dir "$assets" --with skills,mcp
}
install_from_pipe
test -s "$HOME/.claude/skills/sagitta/SKILL.md"
test -s "$HOME/.agents/skills/sagitta/SKILL.md"
test -s "$HOME/.claude.json"
test -f "$HOME/.codex-registered"
# Repeated installs must not replace an existing MCP registration.
install_from_pipe

"$installed" --home "$data" service install --model fake

sed "s#__FIXTURE__#$repo/examples/review-requests/fixture.json#" "$repo/examples/review-requests/workflow.json" > "$work/workflow.json"
"$installed" --home "$data" task create -f "$work/workflow.json"
"$installed" --home "$data" task run review-requests --wait

# Deliberately omit --home during upgrade. The data location must come from
# the existing plist, and the task and its completed run must still exist.
install
[ "$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:3' "$plist")" = "$data" ]
[ "$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:5' "$plist")" = fake ]
"$installed" --home "$data" task show review-requests >/dev/null
"$installed" --home "$data" run list | grep -q review-requests

# A damaged checksum must leave the previous launch agent in place.
mkdir "$work/bad-assets"
cp "$assets"/*.tar.gz "$work/bad-assets/"
sed -E 's/^[0-9a-f]{64}/0000000000000000000000000000000000000000000000000000000000000000/' \
    "$assets/SHA256SUMS" > "$work/bad-assets/SHA256SUMS"
cp "$plist" "$work/previous.plist"
cp "$installed" "$work/previous-binary"
if install --archive-dir "$work/bad-assets" --home "$work/other-data"; then
    echo 'Install unexpectedly accepted a mismatched checksum.' >&2
    exit 1
fi
cmp "$work/previous.plist" "$plist"
cmp "$work/previous-binary" "$installed"
[ ! -d "$work/other-data" ]

# A loaded job with a service that cannot open its database is also a failed
# install. Roll back the executable and launch agent just as on bootstrap failure.
mkdir -p "$work/broken-data/sagitta.db"
if install --home "$work/broken-data" > "$work/broken-install.log" 2>&1; then
    echo 'Install unexpectedly accepted a service that never started.' >&2
    exit 1
fi
grep -q 'did not become ready' "$work/broken-install.log"
cmp "$work/previous.plist" "$plist"
cmp "$work/previous-binary" "$installed"
[ -f "$TEST_LAUNCHCTL.loaded" ]

# Fail each of the new agent's bootstrap attempts, then allow the previous
# agent to load again.
printf '11\n' > "$TEST_LAUNCHCTL.failures"
if install --home "$work/other-data"; then
    echo 'Install unexpectedly succeeded after a bootstrap failure.' >&2
    exit 1
fi
cmp "$work/previous.plist" "$plist"
cmp "$work/previous-binary" "$installed"
[ -f "$TEST_LAUNCHCTL.loaded" ]
printf 'macOS install, upgrade, and rollback verified.\n'
