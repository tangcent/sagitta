# Sagitta

[![Test](https://github.com/tangcent/sagitta/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/tangcent/sagitta/actions/workflows/test.yml)
[![codecov](https://codecov.io/gh/tangcent/sagitta/branch/main/graph/badge.svg)](https://codecov.io/gh/tangcent/sagitta)

Sagitta is a local-first automation project for turning natural-language requests into inspectable workflows. An LLM helps work out the steps when you create or change a task. A background service then runs the saved workflow when its trigger fires.

**Status** — Available on macOS, Linux, and Windows. Use the CLI, agent skill, or MCP server to
plan, review, and schedule workflows. Code steps need a platform sandbox
(`sandbox-exec` on macOS, bubblewrap on Linux) and are unavailable on Windows.
The optional local dashboard shows approved versions, run history, and step
results. It can pause and resume schedules, run approved workflows, and cancel
active runs. Workflows can also be created and edited there through the same
review and approval path as the CLI. The dashboard also manages the published
tool catalog and provider settings, routes, and roles.

Workflows support sandboxed JavaScript, versioned tools, registered MCP servers,
selected GitHub CLI operations, and stored skill resources. Scheduled model
steps can use a configured API provider or the Codex CLI's existing sign-in.

Install the CLI and background service from
[GitHub Releases](https://github.com/tangcent/sagitta/releases).
The native desktop app is deferred and not part of the near-term entry points; see the
[implementation roadmap](docs/implementation-plan.md).

## Install

Every install starts from the same base: the Sagitta CLI and its background service. The web dashboard, the agent skill, and the MCP server are optional components that the CLI adds on top.

| Method | How |
| --- | --- |
| CLI | Run the installer for your platform below. |
| Agent skill | Install the CLI, then run `sagitta install skills`. |
| MCP server | Install the CLI, then run `sagitta install mcp`. |

### Install from a terminal

| Platform | Installer |
| --- | --- |
| macOS, Linux | `install.sh` (shell) |
| Windows | `install.ps1` (PowerShell) |

#### macOS and Linux

```sh
curl -fsSL https://github.com/tangcent/sagitta/releases/latest/download/install.sh | sh
```

To install the CLI and service together with the Sagitta skill and MCP server
for Claude Code and Codex on your PATH, pass the components up front:

```sh
curl -fsSL https://github.com/tangcent/sagitta/releases/latest/download/install.sh | sh -s -- --with skills,mcp
```

<details>
<summary>What the installer does</summary>

The installer picks the right archive, verifies its SHA-256 checksum, and
installs `sagitta` in `~/.local/bin`. It adds that folder to your shell profile;
open a new terminal or source the profile to use it. It registers the background
service with launchd on macOS or a systemd user unit on Linux and waits for the
socket to respond. On a headless Linux machine without a systemd user session,
the CLI is still installed and the installer prints a warning with the exact
`sagitta service install` command and `sagitta service status` to check later.
The Web dashboard is off by default; run `sagitta install web` to enable it.
Code steps need bubblewrap on Linux. You can also
[build from source](#development).

</details>

#### Windows

Run this in either Command Prompt or PowerShell:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -Command "irm https://github.com/tangcent/sagitta/releases/latest/download/install.ps1 | iex"
```

<details>
<summary>What the installer does</summary>

The installer picks the amd64 or arm64 archive, verifies its SHA-256 checksum
with `Get-FileHash`, installs `sagitta.exe` under
`%LOCALAPPDATA%\Programs\Sagitta`, and adds that folder to the user PATH. Open a
new terminal afterwards, or refresh `$env:Path` in the current one. It registers
the background service as a per-user Scheduled Task and waits for the socket to
respond; use `sagitta service status` to check it. If task creation is
restricted, the CLI is still installed and the installer prints a warning with
the exact `sagitta service install` command. The Web dashboard is off by
default; run `sagitta install web` to enable it. Code steps do not run on
Windows; fixed operation steps and model steps do.

</details>

See the [installation guide](docs/install.md) for pinned versions, upgrades,
offline installs, local package builds, and how to pass `-With skills,mcp` on
Windows.

### Upgrade

Once the CLI is installed, `sagitta update` installs the latest release over
the current executable. It verifies the archive against the release's
`SHA256SUMS`, runs the new executable once before replacing the old one, and
restarts a registered background service. `sagitta update --check` only
reports whether a newer release exists, `sagitta update vX.Y.Z` pins a release,
and `sagitta version` prints what is installed. The executable stays in place,
so shells, the service, and MCP clients keep the same path. If you installed to
a custom folder or update offline, run the installer again instead.

Add the optional components you want after setup.

```sh
sagitta install web
```

```sh
sagitta install skills
```

```sh
sagitta install mcp
```

## How it works

1. Describe what should trigger the task, what information it needs, and what should happen.
2. Sagitta matches the workflow against available tools and model providers. If a capability is missing, it suggests a dependency or connection and asks for the relevant approval or sign-in.
3. Sagitta generates code or direct tool calls for steps it can determine in advance. Steps that require judgment use explicit model steps. When part of that code is likely to be useful elsewhere, Sagitta can propose it as a reusable tool.
4. Review the code, the permissions it needs, and any actions that write data or send messages, test it, then register it. Registering approves that version of the workflow. Later changes to its code or actions need approval again.
5. The background service runs the saved workflow independently of the chat that created it. Inspect the task and its execution history as it runs.

For example, ask Sagitta to check your GitHub PRs every hour and notify you in Lark when a review needs your attention. A script fetches reviews and filters out changes already seen, using state the task keeps between runs. A rule can handle explicit change requests. If a new comment needs interpretation, a model summarizes it for the notification step. A run with no relevant changes can finish with zero model calls.

## Entry points

| Entry point | How it reaches the core |
| --- | --- |
| Desktop app | Deferred; not part of the near-term entry points. |
| Web dashboard | Primary user surface, off by default. After `sagitta install web`, the background service serves the local task, run, and workflow editor dashboard. Reopen it with `sagitta web`. Tools and Providers pages share the same Core state as the CLI. |
| CLI | Control and diagnostics surface; CLI read/write commands call the service over the local socket. |
| Agent skill | An agent follows the Sagitta skill and calls the CLI. |
| MCP server | An agent calls a Sagitta MCP tool, which invokes the CLI. |

Agents such as Claude and Codex can use either integration to relay requests for user input. For example, an agent can ask whether to install an integration, guide you through GitHub or Lark sign-in, and resume the same task draft afterward.

The dashboard is off by default. With the service registered, `sagitta install
web` turns it on and opens a one-time sign-in link. Use `sagitta web` for a new
link or `sagitta web open --print` to open it yourself. The installer never
opens a browser or enables Web by itself. The dashboard shows task schedules,
approved workflow versions, and the last 50 runs per view, with step results and
model usage. It listens only on loopback, at `http://127.0.0.1:47659` by default;
pass `--web-listen 127.0.0.1:PORT` to `sagitta serve` or `sagitta service install`
to pin another loopback port. Browser sessions end
when the service stops or you run `sagitta uninstall web`.

From a task page, pause or resume its schedule, run the approved workflow now,
or edit its definition. From an active run page, request cancellation and
refresh to see the result. The Drafts page lists in-progress edits. Describe a
task in plain words and the configured planner writes the workflow. Each draft
shows the steps as a diagram with arrows for output references and conditions;
select a node to jump to its step editor, where you can change IDs, inputs and
conditions, and add, remove or reorder steps. Adding or moving rows only changes
the form until you choose Save steps. The raw workflow JSON is available under
Edit workflow JSON. The page then shows the review, tests from empty state, and
registers the version you reviewed. If the planner asks a question, answer it in
the browser and planning continues. Writing a test that can reach outside
Sagitta needs an explicit confirmation. Workflows can also be created and edited
through the CLI or an agent.

The Tools page lists the latest version of each published tool and can review or
publish a pasted `tools.Def` JSON document. The Providers page adds, edits and
removes provider accounts and saves Planner / Runtime routes and default roles.
Credential references (`key-ref`) are preferred; an inline token uses a password
input and is never echoed on the page. An inline token is kept when the edit form
leaves the token field empty.

## Tasks and tools

- List and inspect tasks, create and edit them, pause or resume their schedules, and delete task definitions. Stop an active run separately.
- Browse past executions and inspect their outcomes, step logs, and model usage.
- Browse installed skills and tools, as well as reusable tools that Sagitta has generated and you have approved while planning tasks. In the Web dashboard, review and publish reusable tools and manage provider settings without leaving the browser.

## Development

Requires Go 1.26. The service stores everything in one directory:
`~/Library/Application Support/Sagitta` on macOS, `$XDG_DATA_HOME/sagitta` or
`~/.local/share/sagitta` on Linux, and `%APPDATA%\Sagitta` on Windows. Override
it with `$SAGITTA_HOME` or `--home`.

```sh
go build -o sagitta ./cmd/sagitta
```

Register the background service for a source build (release installers do this
automatically):

```sh
./sagitta service install
./sagitta service status
```

Use `./sagitta serve` only when you want a foreground development process.

### Plan a task from plain words

Planning happens in the agent session you already use (Claude Code, Codex or another). Sagitta hands the session a brief with the request, the operation catalog, the registered sources and the workflow format. The session writes the workflow and submits it. Sagitta validates it and shows the review. No planner API key is needed.

Register the source the task should read, then describe the task:

```sh
./sagitta source add reviews --fixture examples/review-requests/fixture.json --description "review requests and comments"
./sagitta draft create "Every five minutes, check my configured source for new review requests. Log explicit requests directly, summarize ambiguous comments, and remember what was handled."
```

The draft waits for the workflow. In your agent session, read the brief and submit the workflow the session writes:

```sh
./sagitta draft brief <draft>
./sagitta draft submit <draft> --revision <n> -f workflow.json --summary "what it does, in two or three sentences"
```

An invalid workflow is rejected with every problem listed, and the draft stays as it was, so the session can fix it and submit again. A valid one makes the draft ready for review: it shows the trigger, every step and what it reads and writes. `draft answer` records more instructions from you for the session to pick up in the brief. Test the draft, then register it to approve that version:

```sh
./sagitta draft test <draft>
./sagitta draft register <draft> --revision <n>
```

By default, `draft test` rejects workflows that can write outside Sagitta or
start an outbound MCP server in the test. Review those effects first. To allow
real writes for one test, pass `--allow-writes --revision <n>` with the reviewed
revision. Every test starts from empty task state and discards it afterward.

`draft create "<change>" --task <task>` starts a change to an existing task the same way. Every draft command takes `--json` and returns `draft_id`, `revision`, `state`, `next_action` and `summary`, so an agent can drive it.

### Connect a model when you first need one

Open the dashboard and select **Plan workflow** on a new draft. If planning
needs an account, select **Discover accounts** to see the service's available
accounts and models. **Preview routes** shows the proposed Planner and Runtime
orders. Review them, then select **Apply routes and continue planning** to save
the defaults and resume the same draft. If an account is missing, the draft
shows how to sign in with `codex login` or add a Claude or DeepSeek API key.
You can also choose a detected account for planning only. An interactive
`sagitta draft create` can offer a detected account in the terminal.

The planner writes workflow drafts. A workflow only needs a runtime account
if it has model steps. Its review shows the runtime accounts and any setup
needed before those steps can run.

### Manage model routes manually

After installing Sagitta, inspect the service's model inventory and preview the
default model orders:

```sh
sagitta provider inventory
sagitta provider init
sagitta provider init --apply
sagitta provider routes
```

The inventory reports local sign-ins and queries the account catalogs for
configured API providers and a signed-in Codex CLI. The service can also
discover Claude or DeepSeek API accounts from its environment. Claude Code
sign-in is shown for discovery. Sagitta calls Claude through its API.

Initialization asks one available model to propose two ordered lists. The
planner route is used to build workflows, and the runtime route is used for
model steps. Each target is a provider account and a model ID. Once applied,
the service tries the next target on a provider availability failure. A
model step that explicitly names a provider uses that account directly.
`provider init --apply` saves the proposal shown by the latest preview when
it is under 30 minutes old and the provider settings have not changed since;
otherwise it generates a new proposal and saves that.

Use `sagitta --json provider routes` to export the orders, then
`sagitta provider routes --file routes.json` to set them explicitly. Each
file contains a `planner` and a `runtime` array of
`{"provider":"account-name","model":"model-id"}` objects. An omitted or
empty role uses its existing provider default.

### Record model profiles

A model profile stores documented facts about one exact model ID: its
lifecycle, capabilities, prices or allowance, source, and when it was checked.
Profiles help routing reasons cite evidence. A profile never adds a model:
`model profile check` marks a profile ineligible when no account of the same
type offers that exact model, and lists account models that still lack a
profile.

```sh
sagitta model profile set anthropic claude-sonnet-4-5 \
  --lifecycle stable --capability planning --capability structured-output \
  --access api --input-price 3 --output-price 15 --currency USD \
  --source https://docs.anthropic.com/en/docs/about-claude/models \
  --checked 2026-12-13
sagitta model profile list
sagitta model profile check
sagitta model profile refresh            # preview proposals for missing or stale profiles
sagitta model profile refresh --apply    # save the proposals
sagitta model profile remove anthropic claude-sonnet-4-5
```

`model profile refresh` reads the official pages listed for each provider
type, sends only the public model IDs and page text to the planner model, and
proposes profiles with the page as their source. It skips profiles that are
still current, reports models no account offers as ineligible, and saves
nothing unless you pass `--apply`. Account details, credentials, and task
inputs never leave Sagitta.

A checked profile needs a source. Profiles checked more than 90 days ago are
reported as stale, and profiles without a checked date as unknown, so missing
evidence stays visible instead of being guessed.

### Compare models on fixtures

`sagitta model evaluate` runs the same fixtures against every eligible account
model and reports passes, average latency, errors, and a cost estimate when
usage and documented pricing are both known. The report is shortlist
evidence: it narrows the choice, while real task runs confirm it.

```sh
sagitta model evaluate
sagitta model evaluate --type anthropic
sagitta model evaluate --fixtures ./evaluation/fixtures --report evaluation.md
```

Each fixture file in `--fixtures` is one JSON object with `name`,
`instructions`, `input`, `expected`, and `match` (`exact`, `contains`, or
`json`). Without `--fixtures`, three built-in fixtures check instruction
following, JSON output, and ignoring instructions embedded in input.

### Model steps

Model steps run unattended in the service and need a model provider. DeepSeek works through its JSON mode. Credentials normally stay where they are: `keychain:SERVICE` reads a generic
password from the platform's credential store — the login keychain on macOS,
libsecret through `secret-tool` on Linux, and Credential Manager on Windows —
even when the service runs in the background, and `env:NAME` reads a variable
from the service's environment (default `env:DEEPSEEK_API_KEY`). An inline token can be supplied with `--key` or typed into the interactive prompt; it is stored unencrypted in Sagitta's local database, separately from the provider list, and never printed by `provider list`, including `--json`. `provider set` keeps a stored token unless you pass a new `--key`, a `--key-ref`, a different `--type`, or `--clear-token`, which removes the stored token and falls back to a key-ref or the provider's own lookup. `provider add --name` refuses a name that already exists.

```sh
./sagitta provider add deepseek                       # prompts for token, lists models, confirms the default
./sagitta provider add deepseek --key "$TOKEN" --planner
security add-generic-password -s sagitta-deepseek -a sagitta -w
./sagitta provider set deepseek --type deepseek --key-ref keychain:sagitta-deepseek
```

The `security` command above is macOS. On Linux, store the same reference with
`secret-tool store --label='Sagitta deepseek' service sagitta-deepseek account sagitta`.
On Windows, use `cmdkey /generic:sagitta:sagitta-deepseek /user:sagitta /pass:...`.
The same `keychain:` reference works with all three backends.

Several providers of the same type can coexist: repeated `add deepseek` creates `deepseek`, `deepseek-2`, and so on. Without an explicit route, a default role tries them in configuration order when a call fails (not when the call was cancelled or the request itself was rejected, such as an HTTP 400 or a refusal); steps that name a provider explicitly do not switch. After add or remove, an interactive terminal shows the available providers and asks you to confirm the planner and runtime choices. `provider list` shows the assigned roles.

The default model is `deepseek-flash` with thinking off (`--effort none`); `--effort low|high|max` turns it on. A Claude provider (`--type anthropic`) also works for model steps. Adding `--planner` to a provider makes the service plan drafts itself with that provider instead of handing them to your agent session; `draft create --planner agent|service` chooses per draft. A configured Codex account can also serve as planner through an explicit route.

`sagitta provider discover` reports Claude Code and Codex sign-in status from
the service. To use an existing ChatGPT sign-in in the Codex CLI for scheduled
model steps, run:

```sh
sagitta provider set codex --type codex --runtime
```

If the service cannot find Codex, add `--cli-path "$(command -v codex)"`.
In an interactive terminal, Sagitta can offer the signed-in Codex CLI when a
workflow needs a default model provider. Ordinary task and history commands
show a one-time hint when setup needs attention. MCP and the Sagitta skill
return the same guidance to the calling agent so it can ask the user.
Use a current Codex CLI and sign in as the same user running the service.
Sagitta passes step instructions and inputs to Codex, which sends them to the
model using that sign-in. This requires no Sagitta API key. Each call starts a
fresh, noninteractive session with user configuration, shell tools, web
search, MCP servers, and plugins disabled. Service-side workflow planning
can also use an explicit Codex route.

### Hand-written workflows and a fake model

`serve --model fake` replaces the configured provider for model steps with a deterministic stand-in, so workflows run without an API key. To register and run the first workflow by hand (its fixture path must be absolute):

```sh
sed "s#__FIXTURE__#$PWD/examples/review-requests/fixture.json#" examples/review-requests/workflow.json > /tmp/review-requests.json
./sagitta task review -f /tmp/review-requests.json
./sagitta task create -f /tmp/review-requests.json
./sagitta task run review-requests --wait
./sagitta run list
```

The first run logs the explicit review request and makes one model call for the ambiguous comment. Running it again makes zero model calls, because the task remembers what it handled. Other commands: `task list|show|edit|pause|resume|delete`, `run show|cancel`, `ops list`, `draft list|show`, `provider add|list|remove`, `source list|remove`, `version`, `update`, and `--json` on any of them. `sagitta help` lists them all.

Release installers register this per-user service automatically. For a source
build, install it with:

```sh
./sagitta service install
./sagitta service status
./sagitta service uninstall
```

The backend depends on the platform: a launch agent on macOS, a systemd user
unit on Linux (enabled and started with `systemctl --user`), and a
logon-triggered Scheduled Task on Windows that `service install` also starts
right away. Each runs `sagitta serve --home DIR` as the current user, restarts
it if it stops, and writes its log to `DIR/logs/service.log`. In `--json`
output, `service status` reports the registration as `service_registered` and
`service install`/`uninstall` report the generated plist, unit, or task XML as
`definition`, each with `kind` naming the backend (`launch agent`,
`systemd user service`, or `scheduled task`). The earlier keys
`launch_agent_loaded` and `plist` are still reported with the same values.
`sagitta service plist` prints the definition for the current platform without
installing it; the command name is kept for compatibility.

### Code steps and platform isolation

Code steps run JavaScript in a worker process under an OS sandbox. Sagitta
refuses a code step when the sandbox is unavailable instead of running it
unsandboxed:

| Platform | Isolation | Notes |
| --- | --- | --- |
| macOS | `sandbox-exec` | Deny-by-default profile shipped with macOS. |
| Linux | bubblewrap (`bwrap`) | Deny-by-default namespaces; install bubblewrap and enable unprivileged user namespaces. |
| Windows | none | Code steps are refused; use fixed operation steps or model steps instead. |

To let an agent client create tasks for you, add the skill, the MCP server, or both:

```sh
./sagitta install skills      # writes ~/.agents/skills/sagitta and links it into detected clients; --dir for another client
./sagitta install mcp         # prints the command that adds the server to Claude Code, Codex or TRAE
```

Workflows can also call the tools of an MCP server you register. Review the tools first, then add the server. It runs as you, outside the code sandbox, whenever a task calls one of its tools:

```sh
./sagitta mcp-server review tracker --env API_TOKEN=keychain:tracker-token -- tracker-mcp --stdio
./sagitta mcp-server add tracker --env API_TOKEN=keychain:tracker-token -- tracker-mcp --stdio
```

When a task needs something that is not installed, such as fetching web pages, the draft can come back with an `install` action from a small curated catalog. It shows the package, its pinned version and the commands to install it only for Sagitta or system-wide. Sagitta never runs them itself: run them, then `./sagitta draft recheck <draft> --revision <n>` registers the program and the planning continues. `draft decide <draft> --revision <n> --decline` plans without it.

Workflows can also run a few fixed GitHub CLI operations, such as listing pull requests, reading their checks and merging one at a given commit. These use your own `gh` sign-in, so Sagitta needs no GitHub token for them. Review shows each `gh` command. A draft that uses one waits until `gh` is installed and signed in, and then `draft recheck` continues it. `./sagitta cli list` shows what the service finds:

```sh
gh auth login
./sagitta cli check gh
```

Skills installed for your agents can guide planning too. Store one, and the brief shows its instructions and files. Code steps can read its files, such as reference data or templates, but nothing in it runs. Sagitta keeps its own copy, so a task keeps the version it was approved with after the skill folder changes. Add the folder again to store a new version:

```sh
./sagitta skill list --available
./sagitta skill add ~/.claude/skills/<name>
```

Workflows whose code calls GitHub need a GitHub connection. Store a fine-grained
token in the platform credential store (see above for the Linux and Windows
commands) and connect it; Sagitta keeps only the reference:

```sh
security add-generic-password -s sagitta-github -a sagitta -w
./sagitta connection set github --key-ref keychain:sagitta-github
```

Run the tests with `go test ./...`. The workflow format is described in [internal/workflow/workflow.go](internal/workflow/workflow.go), and [examples/review-requests](examples/review-requests) holds the first workflow.

## Documentation

- [Branch and commit conventions](.skills/git-commit/SKILL.md)
- [Architecture](docs/architecture.md)
- [Task creation and user interaction](docs/task-creation.md)
- [Task management and tool catalog](docs/task-management.md)
