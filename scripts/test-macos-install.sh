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
pid=
stop_service() {
    if [ -n "$pid" ]; then
        kill "$pid" 2>/dev/null || :
        wait "$pid" || :
        pid=
    fi
}
cleanup() {
    stop_service
    rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
unset SAGITTA_HOME SAGITTA_SOCKET
export HOME="$work/home"
export TEST_LAUNCHCTL="$work/launchctl"
export PATH="$work/bin:$PATH"
mkdir -p "$HOME" "$work/bin"
cat > "$work/bin/launchctl" <<'FAKE'
#!/bin/sh
set -eu
case $1 in
    print) [ -f "$TEST_LAUNCHCTL.loaded" ] ;;
    bootout) rm -f "$TEST_LAUNCHCTL.loaded" ;;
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
        touch "$TEST_LAUNCHCTL.loaded"
        ;;
    *) exit 99 ;;
esac
FAKE
chmod +x "$work/bin/launchctl"

install() {
    sh "$assets/install.sh" "$version" --archive-dir "$assets" "$@"
}
installed=$HOME/.local/bin/sagitta
data=$work/data
plist=$HOME/Library/LaunchAgents/dev.sagitta.service.plist
install --home "$data"
[ -x "$installed" ]
[ -f "$TEST_LAUNCHCTL.loaded" ]
[ "$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:0' "$plist")" = "$(cd "$(dirname "$installed")" && pwd -P)/sagitta" ]

"$installed" --home "$data" service install --model fake

start_service() {
    "$installed" --home "$data" serve --model fake > "$work/service.log" 2>&1 &
    pid=$!
    for _ in 1 2 3 4 5; do
        if "$installed" --home "$data" task list >/dev/null 2>&1; then
            return
        fi
        sleep 1
    done
    cat "$work/service.log" >&2
    exit 1
}
start_service
sed "s#__FIXTURE__#$repo/examples/review-requests/fixture.json#" "$repo/examples/review-requests/workflow.json" > "$work/workflow.json"
"$installed" --home "$data" task create -f "$work/workflow.json"
"$installed" --home "$data" task run review-requests --wait
stop_service

# Deliberately omit --home during upgrade. The data location must come from
# the existing plist, and the task and its completed run must still exist.
install
[ "$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:3' "$plist")" = "$data" ]
[ "$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:5' "$plist")" = fake ]
start_service
"$installed" --home "$data" task show review-requests >/dev/null
"$installed" --home "$data" run list | grep -q review-requests
stop_service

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
