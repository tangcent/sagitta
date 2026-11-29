# Install a macOS release

Run the installer from a terminal in your macOS login session.

```sh
curl -fsSL https://github.com/tangcent/sagitta/releases/latest/download/install.sh | sh
```

Use `| sh -s -- --with skills,mcp` to also configure the Sagitta skill and
MCP server in the Claude Code and Codex clients found on your PATH. Either
component can be requested individually. The installer preserves existing
Sagitta MCP registrations. If configuring a component fails, the CLI and
service are still installed.

For a pinned version, choose a release tag from the [releases page](https://github.com/tangcent/sagitta/releases). Replace `vX.Y.Z` below with that tag.

```sh
version=vX.Y.Z
installer=$(mktemp)
curl -fsSL "https://github.com/tangcent/sagitta/releases/download/$version/install.sh" -o "$installer" &&
  sh "$installer" "$version"
rm -f "$installer"
```

The installer selects the Apple Silicon or Intel archive, verifies its SHA-256 checksum, installs Sagitta in `~/.local/bin`, and registers the per-user service with launchd. It waits for the service to respond before reporting success. Add `~/.local/bin` to your shell's `PATH` if it is missing. The service starts at login and runs after you close the terminal. Check it with `sagitta service status`.

For an offline install, put `install.sh`, the matching `.tar.gz`, and `SHA256SUMS` from the same release in one directory and run `sh install.sh vX.Y.Z --archive-dir .`. Set the executable location with `--bin-dir` and the service data location with `--home`. The default data location is `~/Library/Application Support/Sagitta` (or `SAGITTA_HOME` if set during the first install).

## Upgrade an existing installation

Run the same command with the new release tag. The installer reuses the data location and model option from the existing default launch agent, replaces the executable, and restarts the agent. Tasks, approvals, and run history stay in the existing data directory. Use the same `--bin-dir` as the previous install so your shell and MCP clients still resolve the same executable. For a custom data directory, add the corresponding `--home` to CLI commands or set `SAGITTA_HOME` in your shell.

If the new launch agent cannot be registered or the service fails to respond during startup, the installer restores the previous executable and launch agent when present. The service may interrupt an in-progress run during upgrade, so check `sagitta run list` if a task was active.

To stop and remove the agent, run `sagitta service uninstall`. It leaves your data directory intact. The Sagitta skill and MCP entry point can be installed separately with `sagitta install skills` and `sagitta install mcp`.

## Build packages locally

```sh
scripts/package-macos.sh v0.1.0 /tmp/sagitta-release
scripts/test-macos-install.sh v0.1.0 /tmp/sagitta-release
```

The first command needs Go and produces separate macOS archives for Apple Silicon and Intel, the installer, and `SHA256SUMS`. The second command uses the native archive, an isolated home, and a stand-in for launchd that starts the real service. It verifies installation, upgrading with saved task data, and restoring the previous agent after a registration or startup failure. The GitHub release workflow runs the Go tests and this check before publishing artifacts for a `vMAJOR.MINOR.PATCH` tag.
