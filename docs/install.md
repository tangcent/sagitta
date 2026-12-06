# Install a release

Sagitta runs on macOS, Linux, and Windows. A release contains a CLI archive for
each platform, a shared `SHA256SUMS`, and two installers: `install.sh` for
macOS, Linux, and Windows Git Bash, and `install.ps1` for Windows PowerShell.
Run the installer from a terminal in your login session. The CLI and background
service are the base layer; the web dashboard, the agent skill, and the MCP
server are optional components added later.

## macOS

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

The installer selects the Apple Silicon or Intel archive, verifies its SHA-256 checksum, installs Sagitta in `~/.local/bin`, and registers the per-user service with launchd. It waits for the service to respond before reporting success. It adds `~/.local/bin` to your shell profile when the directory is not already on `PATH`; open a new terminal or source that profile to use `sagitta` in the current shell. The service starts at login and runs after you close the terminal. Check it with `sagitta service status`.

After installation, the Web dashboard is off by default and is the primary user surface. Run `sagitta install web` to enable it, then use `sagitta web` for a one-time sign-in link. The installer does not enable Web or open a browser by itself.

For an offline install, put `install.sh`, the matching `.tar.gz`, and `SHA256SUMS` from the same release in one directory and run `sh install.sh vX.Y.Z --archive-dir .`. Set the executable location with `--bin-dir` and the service data location with `--home`. The default data location is `~/Library/Application Support/Sagitta` (or `SAGITTA_HOME` if set during the first install).

## Linux

Run the installer from a terminal in your Linux login session:

```sh
curl -fsSL https://github.com/tangcent/sagitta/releases/latest/download/install.sh | sh
```

Use `| sh -s -- --with skills,mcp` to also configure the Sagitta skill and MCP
server in the Claude Code and Codex clients found on your PATH. Either component
can be requested individually. Existing Sagitta MCP registrations are
preserved, and a failure configuring a component still leaves the CLI installed.

For a pinned version, choose a release tag from the
[releases page](https://github.com/tangcent/sagitta/releases) and replace
`vX.Y.Z` below with it:

```sh
version=vX.Y.Z
installer=$(mktemp)
curl -fsSL "https://github.com/tangcent/sagitta/releases/download/$version/install.sh" -o "$installer" &&
  sh "$installer" "$version"
rm -f "$installer"
```

The installer selects the amd64 or arm64 archive, verifies its SHA-256 checksum,
installs Sagitta in `~/.local/bin` (or `--bin-dir`), and verifies the executable
before replacing an older one. When the directory is not already on `PATH`, the
installer appends it to your shell profile; open a new terminal or source that
profile to use `sagitta` in the current shell. It then calls `sagitta service
install`, which registers or refreshes the systemd user unit, starts or restarts
the service, and waits for the socket to respond. If there is no systemd user
session, the CLI is still installed: the installer prints a warning with the
exact `sagitta service install` command and `sagitta service status` to check
later.

`service install` writes `~/.config/systemd/user/sagitta.service`, runs
`systemctl --user daemon-reload`, enables the unit, restarts it so a first
install starts the service and an upgrade runs the new version, and waits
for the service to respond. It needs a working `systemctl --user` (a systemd
user session). The service runs `sagitta serve --home DIR` as your user and
restarts if it stops. The default data directory is `$XDG_DATA_HOME/sagitta`,
or `~/.local/share/sagitta` when `XDG_DATA_HOME` is unset; `SAGITTA_HOME`
overrides it on a first install. Code steps need bubblewrap (`bwrap`) on Linux;
without it those steps are refused rather than run unsandboxed.

On upgrade, `service install` refreshes the unit definition and restarts the
service so it runs the new version. The Web dashboard is off by default and is
the primary user surface. Run `sagitta install web` to enable it, then use
`sagitta web` for a one-time sign-in link; the installer does not open a
browser.

For an offline install, put `install.sh`, the matching `.tar.gz`, and
`SHA256SUMS` from the same release in one directory and run
`sh install.sh vX.Y.Z --archive-dir .`. Set the executable location with
`--bin-dir` and the service data location with `--home`.

`install.sh` also serves macOS and Windows Git Bash: it selects the archive and
service behavior for the current platform.

## Windows

The Windows installer is a PowerShell script. If your terminal is `cmd`, switch
to PowerShell for the install:

```cmd
powershell -NoProfile -ExecutionPolicy Bypass -Command "irm https://github.com/tangcent/sagitta/releases/latest/download/install.ps1 | iex"
```

In a PowerShell session, run:

```powershell
irm https://github.com/tangcent/sagitta/releases/latest/download/install.ps1 | iex
```

To pass options, download the script and run it explicitly. For a pinned
version with the agent components configured up front:

```powershell
$version = 'vX.Y.Z'
Invoke-WebRequest -Uri "https://github.com/tangcent/sagitta/releases/download/$version/install.ps1" -OutFile install.ps1
powershell -ExecutionPolicy Bypass -File .\install.ps1 -Version $version -With skills,mcp
```

`-With` accepts `skills`, `mcp`, or `skills,mcp`; both components need Claude
Code or Codex on your PATH. A failure configuring a component still leaves the
CLI installed. In a source checkout the script requires an explicit `-Version`
because it has no baked-in tag.

The installer selects the amd64 or arm64 `.zip`, verifies its SHA-256 checksum
with `Get-FileHash`, installs `sagitta.exe` in
`%LOCALAPPDATA%\Programs\Sagitta` (or `-BinDir`) and adds that directory to the
user PATH. Open a new terminal, or refresh PATH in the current one, to pick it
up. The data directory is
`%APPDATA%\Sagitta` (or `-DataDir`). The installer calls `sagitta service
install` to register or refresh the background service as a logon-triggered
Scheduled Task and waits for the socket to respond. Check it with:

```powershell
sagitta service status
```

If task creation is restricted, the CLI is still installed: the installer
prints a warning with the exact `sagitta service install` command and
`sagitta service status` to check later. The task runs `sagitta serve --home
DIR` at logon as your user through `schtasks`, with restarts on failure.
`sagitta service plist` prints the task XML without installing it. Code steps
are not available on Windows; fixed operation steps and model steps work there.

If Sagitta is already running, the installer asks before stopping it. After the
executable is replaced, `sagitta service install` refreshes and starts the
Scheduled Task; no foreground `sagitta serve` is needed. The Web dashboard is
off by default and is the primary user surface. Run `sagitta install web` to
enable it, then use `sagitta web` for a one-time sign-in link; the installer
does not open a browser.

For an offline install, put `install.ps1`, the matching `.zip`, and
`SHA256SUMS` from the same release in one directory and run:

```powershell
powershell -ExecutionPolicy Bypass -File .\install.ps1 -Version vX.Y.Z -ArchiveDir .
```

### Windows Git Bash

Git Bash can run the shell installer. It detects Windows, fetches the
`install.ps1` from the same release, converts the paths, and runs it with
PowerShell, so the result matches the PowerShell install above:

```sh
curl -fsSL https://github.com/tangcent/sagitta/releases/latest/download/install.sh | sh
```

Options map to the PowerShell installer: `--bin-dir` to `-BinDir`, `--home` to
`-DataDir`, `--archive-dir` to `-ArchiveDir`, and `--with` to `-With`. For an
offline install, put `install.sh`, `install.ps1`, the matching `.zip`, and
`SHA256SUMS` in one directory and run
`sh install.sh vX.Y.Z --archive-dir .`.

## Upgrade an existing installation

With the CLI installed, `sagitta update` upgrades in place. It asks GitHub for
the newest release, verifies the archive against the release's `SHA256SUMS`,
runs the new executable once before replacing the old one, and restarts a
registered background service. `sagitta update --check` only reports whether a
newer release exists, `sagitta update vX.Y.Z` pins a release, and `--force`
reinstalls the same version or installs an older one. `sagitta version` prints
the installed version. The executable stays where it is, so shells, the
service definition, and MCP client registrations keep the same path.
Restarting the service interrupts a run that is in progress; use
`sagitta run list` if a task was active.

Run the installer instead when the executable lives outside your user's
writable folders, when you update offline, or when the service definition
itself changed. The installer for your platform reuses the data location,
replaces the executable, and keeps tasks, approvals, and run history in the
existing data directory. Keep the same executable directory
(`--bin-dir` on macOS, Linux, and Git Bash; `-BinDir` in PowerShell) so your
shell and MCP clients still resolve the same program. For a custom data
directory, add the corresponding `--home`/`-DataDir` to CLI commands or set
`SAGITTA_HOME` in your shell.

- **macOS.** The installer reuses the data location and model option from the
  existing launch agent, replaces the executable, and restarts the agent. If
  the new agent cannot be registered or the service fails to respond during
  startup, the installer restores the previous executable and launch agent when
  present. The service may interrupt an in-progress run during upgrade, so
  check `sagitta run list` if a task was active.
- **Linux.** The installer restores the previous executable if the replacement
  itself fails. `sagitta service install` refreshes the unit definition,
  restarts the service so it runs the new version, and waits for the socket. If
  registration or startup fails, the installer prints a warning with the exact
  `sagitta service install` command and `sagitta service status` and keeps the
  CLI installed. If the new service fails to respond, `service install` reports
  the log path; install the previous version again to roll back.
- **Windows.** The installer backs up the previous executable and restores it
  if the PATH update fails. `sagitta service install` refreshes and starts the
  Scheduled Task and waits for the socket. If task creation or startup fails,
  the installer prints a warning with the exact `sagitta service install`
  command and `sagitta service status` and keeps the CLI installed. If the new
  service fails to respond, install the previous version again to roll back.

To stop and remove the background service, run `sagitta service uninstall`. It
leaves your data directory intact. The Sagitta skill and MCP entry point can be
installed separately with `sagitta install skills` and `sagitta install mcp`.

## Build packages locally

```sh
scripts/package.sh v0.1.0 /tmp/sagitta-release --os all
scripts/test-package.sh v0.1.0 /tmp/sagitta-release
```

The first command needs Go. It builds Apple Silicon and Intel macOS archives,
amd64 and arm64 Linux archives, and amd64 and arm64 Windows zips, then writes
one `SHA256SUMS` and the two installers. `--os darwin|linux|windows` narrows
the build to one platform; without `--os`, it builds for the host. The second
command checks archive layout, executable type, and checksums offline.

The original macOS scripts remain for the full install smoke test:

```sh
scripts/package-macos.sh v0.1.0 /tmp/sagitta-release
scripts/test-macos-install.sh v0.1.0 /tmp/sagitta-release
```

These use the native archive, an isolated home, and a stand-in for launchd that
starts the real service. They verify installation, upgrading with saved task
data, and restoring the previous agent after a registration or startup failure.
The GitHub release workflow builds all three platforms on their own runners,
runs Go tests, and verifies the packages before publishing artifacts for a
`vMAJOR.MINOR.PATCH` tag.
