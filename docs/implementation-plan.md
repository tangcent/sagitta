# Sagitta implementation plan

Sagitta runs approved workflows on macOS, Linux, and Windows through a background service. The CLI, Web dashboard, and agent entry points share Core. A trigger starts each run of an approved workflow. The workflow handles deterministic work with fixed operations or code. A model runs only when the workflow reaches a declared model step.

## Current status

The cross-platform service, draft and approval flow, and versioned tool catalog are implemented. The dashboard supports editing, reviewing, testing, and approving workflows. The Web dashboard also manages the published tool catalog and provider settings, routes, and roles. Provider initialization supplies independent Planner and Runtime orders. Core supports on-demand, recurring, one-time, polling, and listener triggers through a shared event intake path. The current priority is to make every entry point usable for the core workflow lifecycle. See [Entry-point readiness](#entry-point-readiness) for the next work and its acceptance criteria.

**Stage 1 — runtime and task management**

- Workflow JSON format with typed operation inputs and outputs, references to earlier results, conditions, pinned operation versions and explicit model steps whose output is checked against a JSON Schema subset ([internal/workflow](../internal/workflow)).
- SQLite storage with migrations, a service on a Unix socket in a private directory, and CLI commands to review, create, list, show, edit, pause, resume, delete, run now, cancel and inspect history.
- Cron and one-time timers support one catch-up run or a recorded skip for missed triggers and record overlap skips. Runs left unfinished by a stopped service are marked interrupted without replay. Polling and listener acceptance is recorded below.
- `sagitta service install` runs the service through the host's user-level service manager: a launch agent on macOS, a systemd user unit on Linux, and a logon-triggered Scheduled Task on Windows. All three run `sagitta serve --home DIR` as the current user and restart it if it stops. Checked on macOS: after the CLI exited, the agent ran the first workflow on schedule, and launchd restarted it after its process was killed.

**Stage 2 — natural-language planning**

- `sagitta draft create "<request>"` stores a draft. By default the calling agent session plans it: the draft comes back as `needs_input` with a `plan` action, `draft brief` gives the session the request, conversation, catalog, sources and workflow format, and `draft submit` hands back the workflow. Sagitta validates it like any planner output. With a planner provider configured, the service plans instead, and a question comes back as `needs_input` with a `choose` action. Either way a finished plan is `ready_for_review` with the trigger, steps, effects and pinned operations. Every draft response carries `draft_id`, `revision`, `state`, `next_action` and `summary`. `draft answer`, `draft test` and `draft register` continue the same draft. A call with an old revision is rejected and returns the current draft. Drafts expire after 14 days without changes.
- `--task <task>` starts a draft from a registered task's current version. Registering it goes through the same edit path, so a schedule-only change keeps the approval.
- The planner may use only catalog operations and registered sources (`sagitta source add`). Its output is a validated workflow. The service planner gets its invalid output back with the errors, up to three attempts. An agent session gets the problems from `draft submit` and the draft is left unchanged. The draft records service planner calls and tokens.
- Model providers are configured with `sagitta provider add` (unique name assigned automatically) or `sagitta provider set` (explicit name, replaces that entry). DeepSeek (`--type deepseek`) and Claude (`--type anthropic`) support runtime and planner roles. Codex (`--type codex`) uses the CLI's existing sign-in for runtime and for planning through an explicit route. The first provider runs model steps by default; add and remove then offer the available providers and ask for planner/runtime confirmation in an interactive terminal. Several providers of the same type can coexist; a default role tries them in configuration order on failure, while a step naming a provider does not switch. Set `--planner` or save a planner route to enable service-side planning. Credentials are referenced by `env:NAME`, `keychain:SERVICE`, or SDK lookup; an inline `--key` or prompted token is stored in a separate setting and never serialized into the provider list. `provider add` lists the credential's available models and confirms the default when interactive.
- Tests verify the first workflow from a request: question, answer, review, test run, registration, then scheduled runs with one and then zero model calls. They also verify the agent path (brief, a rejected submit, review, registration) and that the planner is not called by any scheduled run. A scheduled run executes the stored definition, and the runner has no reference to the planner.

Decisions made while implementing:

- Registering a hand-written workflow with `task create`, or a draft with `draft register`, approves that version. The approval is recorded against the CLI or the draft.
- The approval covers the steps with their pinned operation versions. A change to the name, description or trigger keeps the approved version.
- Pausing and then resuming does not catch up on the triggers that fell due while paused.
- Deleting a task lets an active run finish on its version. The name becomes free for a new task.
- Planning defaults to the agent session the user is already in, so no planner API key is needed. The brief and the service planner's prompt share one guide to the workflow format and rules.
- DeepSeek model steps use JSON mode (`deepseek-flash`, thinking off by default). JSON mode guarantees valid JSON but not the schema, so the schema and an example go into the prompt. Sagitta validates the reply and retries once with the errors, as for any provider. A blank reply, which JSON mode can return, is retried once.
- The Claude provider uses the official Go SDK, defaulting to `claude-opus-5-5` with server-side refusal fallbacks enabled. Replies use structured outputs, and Sagitta validates them again against the full step schema, because the API does not accept constraints such as `maxLength`.
- The planner returns the workflow as a JSON string inside its structured reply, because step inputs and model output schemas are free-form objects that structured outputs cannot describe.
- Sources are registered by name with an absolute fixture path, and the planner writes that path into the workflow. Removing a source later does not change saved workflows.
- `draft test` runs the workflow once from empty task state and stores nothing. It rejects external writes and outbound MCP by default. An explicit opt-in applies once to the reviewed draft revision. Model steps still call the runtime provider.
- Go 1.26, because the pure-Go SQLite driver (`modernc.org/sqlite`) needs it.

**Stage 3 — generated code and reusable tools (done)**

- The isolated code runtime is in place ([internal/coderun](../internal/coderun)), and workflows can use it through `code` steps: JavaScript with an output schema and a permission list. Validation parses the code without running it and checks that its permitted operations exist at a pinned version. Review shows each code step's full source, what it may reach, and an effect that is the strongest its permissions allow. The approval covers the source and permissions together, so changing either needs a new approval. Runs record every host call, refused ones marked, and the code's console output. The planning guide describes code steps, so agent sessions and the service planner can write them.
- Reusable tools are in place ([internal/tools](../internal/tools)). A tool is approved, versioned code with typed inputs, an output schema and its own permissions. Each version is immutable and appears in the operation catalog as `name@version`, so workflows pin it, `ops list` and `tool list|show` show it, and later drafts find it in the brief. Both the service planner and an external agent can propose tools with the workflow that uses them. External clients submit them with `draft submit --tool`. Core validates them with the workflow. Review shows each proposed tool's code, permissions, and effects. Registering the approved draft publishes the tools it uses. `tool create` publishes one directly.
- Tests verify the stage 3 criterion for tools: one workflow creates a tool, another reuses that version, and after a second version is published a schedule-only edit keeps the first version pin and its approval.
- The CI-polling and merge example is in [examples/ci-merge](../examples/ci-merge): two tools, `github.pr_status` (read) and `github.merge` (write), and a workflow that polls a pull request every five minutes and merges it once every check passes on its current head commit. Tests run it against a fake GitHub ([internal/testutil/fakegithub.go](../internal/testutil/fakegithub.go)): it waits while checks are missing or running, reports a failing commit once rather than on every poll, does not merge when the head moves between reading the checks and merging, merges at the checked commit once the new head passes, does nothing after merging, and fails the run without merging or changing state when GitHub returns an error. No run makes a model call.
- A code step is JavaScript that defines `main(input)` and returns a JSON object. It runs in a separate worker process, which is the `sagitta` binary itself. The code's only way out is through host calls that the service checks against the step's declared permissions: `sagitta.fetch` reaches only the declared HTTPS hosts, redirects included; `sagitta.readFile` reads only within the declared paths, after resolving `..` and symlinks; `sagitta.op` calls only the declared registered operations. A refused call throws in the code, and every call, refused or not, is recorded with the step.
- Tests show each kind of undeclared access is denied. They also show that code which escaped the interpreter still could not read the home folder or a declared path directly, write a file, connect to the network, look up DNS or start a program. With the sandbox turned off, the same test fails on every one of those.

Decisions made while implementing:

- Code steps are JavaScript in goja, a pure-Go interpreter embedded in the binary. It has no file, network, timer or module access of its own, so the host calls are the only way to reach anything, and nothing extra has to be installed. Agent sessions write JavaScript well.
- The worker runs under a deny-by-default OS sandbox. On macOS that is `sandbox-exec` with a profile that allows only reading the worker binary, the system libraries and the dyld cache, listing `/`, reading sysctl values, and signalling itself; `sandbox-exec` is deprecated but still ships with macOS. On Linux it is bubblewrap (`bwrap`) with unshared user, IPC, PID, network, UTS and cgroup namespaces, read-only system binds, and empty tmpfs mounts for `/tmp` and the home directory. Both are fail-closed: a missing backend returns `ErrNoIsolation` and the code step is refused. Windows has no sandbox backend, so code steps are unavailable there; fixed operation steps and model steps still work.
- Permission checks happen in the service, not the worker, so the worker is never trusted. File reads in the service are safe from symlink swaps because the code cannot create files or links.
- Listing an operation in a step's permissions allows it with any input. The operation's own effect (read, write, state) is what review shows.
- Hosts are declared as `hosts` (GET and HEAD only, shown as a read) or `write_hosts` (any method, shown as a write), so review can tell polling an API from changing something through it.
- Operations a code step calls share the run's state and results, like operation steps, so state they change is committed only when the whole run succeeds.
- A tool version is approved when it is published, separately from the workflows that use it, and a workflow's approval covers the pinned tool versions it names. Because versions never change, approving a workflow once is enough.
- Publishing content identical to the latest version returns that version instead of adding a copy. A draft whose proposed tool would get a different version at registration, because someone published that name meanwhile, is refused and goes back to review.
- Tool names are `group.name` and cannot reuse a built-in operation's name. `safe_to_repeat` cannot be set on a tool that writes.
- A tool's host calls are recorded with the workflow step that called it.
- Code steps time out after 30 seconds unless `timeout_seconds` says otherwise, shorter than the 5 minutes for operation steps, because generated code should not wait long.
- The merge tool sends the head commit whose checks it saw pass, so GitHub refuses the merge if anything was pushed since. The refusal is reported as an unmerged result, not a failed run, and the next poll checks the new head. Without that guard, the test merges a commit whose checks never ran.
- Failing checks are remembered per head commit, so each failing commit is reported once.
- The example's GitHub requests are unauthenticated, which works only for public repositories and the low anonymous rate limit. Credentials for integrations come with stage 4.
- Limits: 30 s per step by default, after which the worker is killed; 256 KiB of code; 1 MiB of output; 5 MiB per fetched response or read file; 1,000 host calls. Memory is limited only softly (`GOMEMLIMIT=256MiB`); macOS does not enforce a hard address-space limit.

**Stage 4 — integrations and agent entry points (in progress)**

- Connections are in place ([internal/connect](../internal/connect)). A connection is the user's sign-in to one integration from a small curated catalog, which has GitHub so far. It stores where the credential lives (`env:NAME` or `keychain:SERVICE`), never the credential: `sagitta connection set github --key-ref keychain:sagitta-github` saves the reference and checks the credential with the integration. `connection list|check|remove` show, verify and revoke it.
- A code step or tool lists the integrations it uses in `permissions.connections`. The service adds the credential to that step's requests to the integration's host, replacing any value the code set, and removes it on a redirect to another host. The code never sees it, and run records name the connection, not the credential. Review shows each use.
- A draft whose workflow uses a connection that is not signed in waits in `needs_input` with a `sign_in` action. The action lists each connection, why it is not signed in (not set up, refused by the integration, or credential not found), where to create the credential, and the commands that store and connect it. After the user signs in, `sagitta draft recheck <draft> --revision N` checks again and moves the same draft back to review. Registration checks again too, so a connection removed after review sends the draft back to `sign_in`. Runs whose connection was removed fail before the code starts, with the reason.
- The CI-merge example now uses the GitHub connection, so it works with private repositories. Tests cover the whole loop against the fake GitHub, which requires the token: waiting for a sign-in, a refused token, a stale recheck, signing out after review, a run that sends the token without the run record holding it, and a run after sign-out.
- `sagitta install skills` writes one shared copy to `~/.agents/skills` and links it into every detected client that does not read that folder: Claude Code, TRAE, WorkBuddy, Kiro, Devin Desktop, Windsurf and Antigravity CLI. Clients that read the shared folder directly, such as Codex and Cursor, need no extra link.
- The agent entry points are in place. `sagitta mcp` is a stdio MCP server ([internal/mcp](../internal/mcp)) whose tools cover the draft loop (`draft_create`, `draft_brief`, `draft_submit`, `draft_require`, `draft_decide`, `draft_answer`, `draft_recheck`, `draft_test`, `draft_register`, `draft_show`, `draft_list`), connections, task listing, inspection, manual runs, pause and resume (`task_list`, `task_show`, `task_run`, `task_pause`, `task_resume`), and run history, details and cancellation (`run_list`, `run_show`, `run_cancel`). Each tool call runs the CLI with `--json` and returns its output as the tool's structured result. The Sagitta skill ([skills/sagitta/SKILL.md](../skills/sagitta/SKILL.md)) tells an agent how to drive the same loop with the CLI directly. `sagitta install skills` writes the skill into an agent client's skills folder, and `sagitta install mcp` prints the commands that add the server to Claude Code, Codex and TRAE.
- A test checks the stage 4 exit criterion with the real binary and service against the fake GitHub ([cmd/sagitta/agents_test.go](../cmd/sagitta/agents_test.go)). Over MCP, the agent plans a draft and gets a `sign_in` action. The user signs in with the CLI, and the agent rechecks and registers the same draft, whose run merges the pull request. The user then signs out, and the same loop runs again through the CLI the way the skill describes. On both paths a recheck with an old revision is refused with `stale_revision` and the current draft. The token never appears in the run record or the service log.
- Outbound MCP tools are in place ([internal/mcpclient](../internal/mcpclient), [internal/mcptools](../internal/mcptools)). `sagitta mcp-server add <name> [--env NAME=keychain:SERVICE] -- <command> [args...]` starts a stdio MCP server, lists its tools and registers them as server version 1. Each tool becomes the operation `mcp.<server>.<tool>@<version>`, so workflows pin it and drafts find it in the brief. `mcp-server review` shows the tools without registering anything. `refresh` adds a version when the server's tools changed, `remove` takes the server out of the catalog, and `list|show` display servers.
- Review marks each MCP step as starting that server, with its command, as the user and outside the code sandbox. It also shows the server's own read-only or destructive claim for the tool. Core accounts for possible writes from every unsandboxed MCP operation in workflow review and run records. A draft test needs explicit approval for the reviewed revision before it can invoke one. The planning brief shows operation metadata and omits launch commands and revoked operations.
- Each call starts the server, checks that the tool is still exactly the definition that was approved, calls it, and stops the server. A changed or missing tool, a tool error and a removed server each fail the run with the reason and the command that fixes it, before the tool is called. Tasks keep their pinned version after a refresh, so they run again only once they are edited and approved against the new version.
- Tests run a fake MCP server against the core. They cover review without registration, the server's environment, outputs from structured and text results, a server that changes a tool after approval, a refresh that keeps the pin, a tool error, the brief's catalog, and removal.
- Install and choose actions are in place ([internal/catalog](../internal/catalog), [internal/core/prereqs.go](../internal/core/prereqs.go)). A curated catalog lists MCP servers Sagitta can offer: Fetch, Git and Time so far, each a PyPI package pinned to one release. The brief lists them as `installable`. When a task needs one, the agent session asks with `draft require <draft> --capability web --reason "..."`. One match returns an `install` action; several return a `choose` action whose `candidates` the user picks from with `draft decide --choose`, or turns down with `--decline`. The install action shows two ways to install: only for Sagitta, in a virtual environment under Sagitta's data folder, or system-wide with pipx. `draft recheck` looks for the program, registers it as an MCP server approved by the draft, and returns the draft to `plan` with the new tools in the catalog. Declining also returns to `plan`, with a note that the capability is not available.
- Tests cover the loop with a fake catalog whose installs start a fake MCP server: an unknown capability, the choice, a stale and an invalid decision, recheck before and after the install, the brief, a capability already installed, registering and running a workflow that uses the new tool, and declining. The end-to-end test asks for Fetch over MCP and declines it.
- CLI integrations are in place ([internal/cliint](../internal/cliint)). The GitHub CLI offers versioned PR operations and a general read-only command operation. The planner can choose argument lists for PR search or REST GET. Core validates the command family and arguments and runs the program directly. The program uses its own sign-in. Existing workflows keep their pinned operation versions.
- Review marks each such step as running the program as the user, outside the code sandbox, with its own sign-in, and shows the argument template. A workflow that uses one waits in `sign_in` until the program is installed and signed in, checked from the service with the program's own status command (`gh auth status`). The action gives the install and sign-in commands, and `draft recheck` continues the same draft. `sagitta cli list|check` shows each program, where the service found it, its version and whether it is signed in.
- Tests run a fake `gh` through the loop: the catalog, review, waiting for the sign-in, a recheck that keeps the revision, registration, a run that lists, checks and merges at the head commit, pending checks that skip the merge, and a run after sign-out that fails with gh's reason. They also check that gh gets none of the service's environment, and that no input can become a flag. The end-to-end test checks `cli list|check` against the real service.
- Installed skill resources are in place ([internal/skills](../internal/skills), [internal/core/skills.go](../internal/core/skills.go)). `sagitta skill add <folder>` reads a skill folder (a `SKILL.md` with a name and description in its front matter, plus companion files) and stores a copy of its text files as version 1 of that skill. Adding the folder again stores a new version only if its files changed. `skill list --available` lists the skills installed for Claude Code, Codex and other agents that use `~/.agents/skills`, and says which are stored and whether the folder changed since. `skill review` shows what would be stored, `skill show <name>[@version] [--file <path>]` shows a version or prints one stored file, and `skill remove` takes a skill out of planning.
- The planning brief lists the stored skills with their files and their `SKILL.md` instructions. The planner carries what a task needs into the workflow: it copies rules into model step instructions, and code steps read companion files such as reference data or templates with `sagitta.readSkillFile("name@version", "path")`. A code step lists the skills it reads in `permissions.skills`, and review shows each one with the folder its copy came from and how many files it holds.
- Tests cover the loop in the core: review without storing anything, a copy that leaves out hidden entries, links and binary files, re-adding an unchanged folder, the brief, review, a run that reads the stored copy, a changed folder that becomes version 2 while the task keeps reading version 1, and removal. They also check that code reads only the skills its step lists and only paths inside the skill, and they check discovery across agents' folders. The end-to-end test finds, stores and reads back a skill through the real service.
- `sagitta provider discover` checks whether Claude Code and Codex are installed and signed in from the service. `sagitta provider set codex --type codex --runtime` enables the Codex CLI for scheduled model steps. The service invokes the CLI without inherited API keys, runs it with tool access disabled, and records its structured reply and reported usage. Claude Code currently supports sign-in discovery.

Decisions made while implementing:

- A connection is signed in by credential reference, which is the shape stage 2 uses for model providers. An OAuth flow needs an app registered with each integration, which this does not yet have. It can be added later behind the same `sign_in` action without changing workflows.
- The check is one GET to an integration endpoint that needs the credential (`/user` for GitHub). A 401 or 403 means the integration refused the credential; anything else, including a missing reference, counts as unavailable. Checks never follow redirects.
- Rechecking a draft whose connections are unchanged does not change its revision, so a polling client does not invalidate its own revision.
- Drafts require their connections before registration. `task create`, which registers a workflow directly, does not, and its runs fail with the reason until the user signs in.
- A connection may name another host (`--host`), for GitHub Enterprise and for the tests' fake GitHub. The credential is sent only to that host. `serve --extra-ca` trusts an extra certificate authority for such a host.
- The MCP server is written directly against the protocol (JSON-RPC over stdio, revisions 2025-06-18 back to 2024-11-05) rather than with an SDK. It needs only initialization, tool listing and tool calls, and this avoids a new dependency in the binary that runs code steps.
- MCP tool calls run the CLI rather than calling the service themselves, as the design says. Both integrations therefore return byte-for-byte the same responses. Free text is passed as `--flag=value`, and identifiers must look like identifiers, so no user text can be read as a CLI flag.
- CLI errors in `--json` mode keep their structured form, including the current draft on `stale_revision`, so agents can continue from it. Text mode still adds a hint for people.
- `sagitta install mcp` prints the commands rather than editing clients' configuration files, because each client manages its own MCP configuration and has a command for it.
- An MCP server version pins its command, arguments, environment references and the full definition of every tool. The definition hash covers the description, the input and output schemas and the annotations, since a changed description or schema can change what a call does. Pins are checked on every call, not trusted from registration.
- A server starts with no inherited environment apart from `PATH`, `HOME`, `USER`, `LOGNAME`, `LANG` and `TMPDIR`. Its secrets are given as credential references (`--env NAME=keychain:SERVICE`), and plain values are refused, so the service's other variables, such as model API keys, never reach a third-party server.
- The server starts for each call rather than staying up. That costs a process start per call but leaves nothing running between runs and needs no lifecycle management. A long-lived server can come later if start-up cost matters.
- Adding a server is the approval to run it. Sagitta cannot sandbox it, because servers are ordinary programs that need their own network and files; review says so plainly instead.
- Sagitta never downloads or installs anything itself. The install action shows the commands, and the user runs them or approves the agent running them; recheck only verifies the program and registers it. Catalog versions are pinned to releases at least two weeks old when the entry was added.
- External planners can request curated installation actions. The service planner inspects capability metadata, asks Core for bounded probes and presents setup choices in the same draft. Core can read stored skill instructions, verify a pinned MCP tool declaration, check connection and CLI sign-in, and try a read-only CLI query without forwarding the JSON records to the planner. MCP tool calls go through workflow review and trial.
- Rechecking an install whose program is still missing does not change the draft's revision, for the same reason as connections.
- The install action follows the platform's Python layout. On Windows it runs `python -m venv` and uses `Scripts\pip.exe` and `Scripts\<bin>.exe`; elsewhere it keeps `python3` and `bin/`. Recheck treats any regular file at the install path as executable on Windows, where there are no execute bits, and accepts a `<bin>.exe` hint.
- Registering the installed server is approved by the draft that asked for it: the user saw the package and its commands in the install action, and review still shows each MCP step before the workflow can run.
- The planner selects commands and arguments from the catalog. Core validates read-only CLI arguments against the adapter's supported command families. A workflow can compute arguments with code, and review shows the code and its permitted operation. The runner starts the program directly with separate arguments.
- The service finds a program on its own PATH and then in the usual install folders (`/opt/homebrew/bin`, `/usr/local/bin`, `~/.local/bin`, `~/bin`), because a launch agent's PATH has only the system folders. It looks again on every call and does not pin the program's version. The program is the user's own installation and updates on its own, and Sagitta pins its argument templates, which are versioned with the operation.
- A program gets `HOME`, `USER`, `LOGNAME`, `LANG`, `TMPDIR` and a `PATH`, plus variables that turn off prompts, update checks and color. A `GH_TOKEN` or model API key in the service's environment never reaches it, so it uses its own sign-in. The sign-in check reads only the exit status of `gh auth status`, because its output can show part of the token.
- A program's sign-in is a `sign_in` need like a connection's, with `not_installed` or `signed_out` as its status. Agents handle both with the same action and recheck.
- `gh pr checks` exits 1 when a check failed and 8 while checks are pending, after printing them. The operation reads the printed checks for those codes, and treats "no checks reported" as an empty list, so a pending run skips the merge instead of failing.
- A failed merge, including one refused because the head moved, fails the run with gh's message. The state is not committed, so the next run checks the new head.
- A skill is stored as a copy, not read from its folder when a task runs. Agents update their skills in place, so a run that read the folder could run instructions or data nobody approved. A stored version never changes, and a workflow pins it like an operation. Adding the folder again after it changes is how the user approves the new version for new and edited workflows.
- Sagitta stores a skill only when the user adds it, and does not read the agents' folders into the brief on its own. Their skills can hold private instructions, and the brief can go to a model provider. `skill list --available` reads only the front matter.
- Only UTF-8 text files are stored, up to 1 MiB each, 8 MiB and 500 files per skill. Hidden entries such as `.git` and links inside the folder are left out, so a link cannot pull in a file from outside the skill. The folder itself may be a link, which is how some agents install skills.
- A skill's scripts do not run. They would need their own runtime outside the code sandbox, and a skill script can do anything. The planner writes a code step for what a task needs from one. Code can read a skill's files as text, so data and templates work as they are.
- Removing a skill keeps its stored versions. Tasks that pin one keep running with the copy they were approved with, while new and edited workflows cannot pin it. This differs from a removed MCP server, whose program is gone; a skill's copy is still in the store.
- CLI arguments after `--` are left untouched, so an MCP server's own command line can contain flags such as `--home` or `--json`. Without this, the CLI read them as its own global flags.

**Stage 5 — Web, installation, and service startup (in progress)**

- The optional loopback dashboard uses the same core as the CLI. It shows tasks, schedules, approved versions, and recent runs with step details and model usage. The service issues one-time sign-in links through its Unix socket. A service restart or disabling the dashboard revokes all browser sessions.

- Browser controls can pause or resume a schedule, start the current approved version manually, and request cancellation of an active run. Mutations use authenticated, same-origin POST requests.

- Browser workflow editing reuses the draft path instead of a separate write path. The dashboard starts a draft from plain words, which the configured service planner turns into a workflow; an edit prefills the approved task's current definition. When planning needs a fact, the draft page shows the question and an answer form continues the same draft through `AnswerDraft`, so a browser user can finish without the CLI. The draft renders a server-side workflow graph in runner order. It shows when a step can be skipped, groups input references inside each step, and links to each step editor. The raw JSON stays in a collapsed panel. Step-level editing changes IDs, input keys and raw JSON values, conditions and timeouts, and can add, remove or reorder steps: row actions only reshape the form, while Save steps submits the rebuilt definition through `SubmitDraft`. Model instructions, code source and permissions stay in the JSON editor so the approval covers them unchanged. The page shows the same review of steps, effects, code and dependencies as the CLI, tests from empty state, and registers the reviewed version. Every mutation carries the last seen revision, so a stale form cannot overwrite a newer draft. A test blocks external writes unless the user explicitly allows them, and registration approves exactly the definition on screen. No browser JavaScript is added, so the loopback dashboard keeps its strict content security policy.

- Release packaging builds Apple Silicon and Intel macOS archives, amd64 and arm64 Linux archives, and amd64 and arm64 Windows zips, with one `SHA256SUMS` and two installers (`install.sh` for macOS, Linux, and Windows Git Bash, and `install.ps1` for Windows PowerShell). Each installer checks the archive checksum, installs the CLI, registers or refreshes the per-user service through the platform manager (a launch agent on macOS, a systemd user unit on Linux, and a Scheduled Task on Windows), and waits for the socket to respond. It supports `--with skills,mcp` (`-With skills,mcp` on Windows) for agent setup. The Web dashboard is the primary user surface but off by default; `sagitta install web` enables it. An isolated smoke test covers macOS installation, upgrade with run history intact, and rollback after a failed service registration; an offline package check covers all three platforms. [v0.1.0](https://github.com/tangcent/sagitta/releases/tag/v0.1.0) was the first macOS release, and the release workflow now publishes archives for all three platforms.
- Web first-run guidance shipped in [#29](https://github.com/tangcent/sagitta/pull/29). When the Planner is missing, the dashboard keeps the original request and draft and offers a planning retry after setup. Review shows Runtime setup guidance before a trial. Fixed steps can still run when the workflow skips all model steps. The draft page discovers accounts and their model catalogs, previews separate Planner and Runtime orders, and applies the reviewed proposal before resuming the same draft. Account sign-in or credential provisioning may still be needed outside Sagitta.
- The Web dashboard now lists published tools and lets a user review and publish a `tools.Def` JSON document through the same Core review and publish path as the CLI. The Web dashboard now manages providers, default roles, and ordered Planner / Runtime routes with server-rendered forms; inline tokens are never echoed. The native desktop app is deferred and is not part of near-term entry-point delivery; only the CLI, Web dashboard, and agent entry points are available today. The Web dashboard is the primary user surface but stays off until the user runs `sagitta install web`. Code steps are also unavailable on Windows because no OS sandbox backend exists there; fixed operation steps and model steps still work. Workflows that need generated code must run on macOS or Linux.

## Core trigger delivery and acceptance

The trigger source detects an occurrence, the Core task manager binds it to
an approved workflow version and claims the run, and the runner executes the
workflow. Manual requests, cron, one-time schedules, polling, and listeners
use the same intake path. SQLite persists trigger state and run history.
See [trigger architecture](architecture.md#manage-triggers-and-runs).

| Capability | Acceptance result |
| --- | --- |
| Manual, cron, and one-time `at` | Existing manual and cron cases passed. An isolated service tested on-time `at`, missed-time catch-up, and a recorded skip. The one-time schedule did not fire twice after restart. Manual runs leave the pending timer intact. |
| Native `poll` | Codex Planner probed a fixture-backed GitHub CLI and selected a read-only poll. Checks without changes created zero runs. A new PR after restart created one run with zero runtime model calls. A second restart and repeated checks did not create another run. Automated tests cover persisted cursors and retry after timeout. |
| GitHub webhook listener | A real draft PR in a dedicated private test repository sent a signed `pull_request.opened` delivery. Codex Planner selected the repository-scoped listener advertised by the running bridge. The first delivery returned HTTP 204 and created one run that logged the PR number, title, and URL with zero runtime model calls. GitHub redelivery and another redelivery after service restart both returned HTTP 204. The run count remained one. The temporary test webhook and HTTPS tunnel were shut down after acceptance. |

The service planner separates the trigger from the work, probes available
capabilities when needed, and matches a listener to the event and scope
advertised in its source catalog. It can choose a bounded poll when a
read-only source fits the request. The runner receives accepted items as
`trigger_event.items`. Fixed checks and fixed workflow steps make zero
runtime model calls.

The GitHub bridge currently handles newly opened PRs for one configured
repository. It exposes a dedicated loopback endpoint for an external HTTPS
proxy or tunnel. The CLI also accepts listener events from local producers.
See [bridge setup and redelivery](task-management.md#receive-github-pr-webhooks).

## Provider initialization and agent roles

Provider discovery and independent routes shipped in [#30](https://github.com/tangcent/sagitta/pull/30).
Run `sagitta provider init` to preview first-time setup and add `--apply` to
save it. Apply uses the latest preview while it is fresh and provider
settings still match.
Setup discovers signed-in local clients and queries supported model
catalogs using the user's existing access. The inventory distinguishes sign-in,
model availability, and structured output support. Claude execution uses the
Claude API. A Claude Code sign-in is reported in the local client inventory. An
unavailable catalog does not stand in for an empty model list.

Sagitta starts with a deterministic preference over catalog candidates to pick
a model for the routing planner. The routing planner receives the inventory and
returns two ordered lists of provider and model pairs, one for workflow planning
and one for runtime model steps. Sagitta validates the lists against the
inventory before saving them. Users can inspect and set the order explicitly.
If there is no eligible model or a recommendation fails verification, setup
reports the problem and the existing settings remain usable.

| Role | Responsibility |
| --- | --- |
| Model routing planner | Recommends the two model orders at initialization or on request, with reasons informed by available capabilities. |
| Workflow planner | Turns a user's request into a reviewable workflow, asking for missing details when necessary. |
| Runtime model step | Executes a specific judgment or transformation with declared input and output. The deterministic runner owns scheduling, tool execution, conditions, and task state. |

Existing providers can retain their credentials and default roles. Explicit
routes name the provider account and model for each candidate and can cross
provider types. Requests naming a provider in the workflow retain that choice.
Planner and Runtime calls follow their saved orders on retryable provider
failures and stop on cancellation or request rejection. Initialization can
try another bootstrap account if one rejects its route proposal request. The
result records the provider and model that answered.

Acceptance covered model discovery, distinct orders, structured output, and
failover with live Codex and DeepSeek. A separate run paired live Codex with a
Claude API fixture and covered failover in both directions. Live Claude API
acceptance is pending credentials.

The planning brief projects registered operations and pinned skill resources
from Core's catalog. Both service and external planners use the same validation
for workflows and reusable tool proposals. Core scopes proposed tools to the
draft and its trial until the user approves registration. The runner starts from an approved workflow and resolves a
runtime provider only when a model step is reached. Acceptance covers an
explicit review request completing without a runtime provider and an ambiguous
comment reaching the model step with only its declared inputs.

## First workflow

"Every five minutes, check my configured source for new review requests. Log explicit requests directly, summarize ambiguous comments, and remember what was handled."

Start with a registered, read-only fixture source. Use the same workflow to verify three cases: no new items produce zero model calls, explicit requests are handled by fixed steps with zero model calls, and an ambiguous comment invokes one model step on a successful first response. A subsequent run with no further changes makes zero model calls. The initial destination is a local result in run history. A live GitHub source and Lark notification can exercise the same workflow after their integrations and approvals are in place.

## Proposed technical baseline

- Use Go for the CLI and background service, SQLite for local state, and a local socket in a user-private directory for CLI-to-service calls. Start the service in the foreground during development and use a per-user service manager for installation: a launch agent on macOS, a systemd user unit on Linux, and a Scheduled Task on Windows.
- Store versioned, validated workflow definitions as JSON. Start with ordered steps, typed input and output, references to earlier results, conditions, registered operations, and explicit model calls. A version pins its reusable tool dependencies. Storing a workflow once is the boundary between planning and execution.
- Keep workflow drafts, approved versions, schedules, runs, and reusable tool versions in the service. The CLI emits human-readable output or structured JSON. The draft response carries a draft ID, revision and next action so an agent can ask a user a question and continue the same draft.
- Define provider and tool interfaces around the operations the first workflow needs. Use a configured model API and a fake provider for tests. Keep credentials with the provider or integration and store references in workflow definitions. Record actual provider-reported tokens when available and show unavailable usage as unknown.

## Implementation sequence

| Stage | Scope | Exit criteria |
| --- | --- | --- |
| 1. Runtime and task management | Implement the workflow format, SQLite storage and migrations, registered fixed operations and the CLI-to-service contract. Start with manually defined workflows. Add create, list, inspect, edit, pause, resume, delete, run now, cancel run, and run history. Include cron with a time zone, overlap handling, missed triggers, and per-user service registration. | A fixed workflow runs on schedule across service restarts with no model provider. Pause, cancellation and deletion have distinct effects. History remains after deletion. |
| 2. Natural-language planning | Add one configured model provider and persist drafts. Turn the request into a trigger, collection, decisions and actions using catalog operations. Add the review and registration path and schema-validated runtime model steps. Show model calls and usage per run. | Run the first workflow from a natural-language request. Review shows the trigger, steps and effects before registration. Verify the zero-call and model-call paths and prove that a scheduled run never calls the planner. |
| 3. Generated code and reusable tools | Let the planner generate task-local code and propose extracting a standalone operation with an input/output schema, dependencies and permissions. Start with one code runtime and a controlled way to invoke registered capabilities. Review the code and its allowed effects before activation. Add a catalog for inspecting reusable versions and finding them from future drafts. | Sagitta creates a reusable tool from one workflow, another workflow reuses that version, and edits preserve existing version pins. Verify the CI-polling and merge example against a fake GitHub capability, including failure and head-change cases. |
| 4. Integrations and agent entry points | Implement registered outbound MCP tools, selected CLI integrations and support for installed skill resources. When a capability or connection is missing, return a structured install, choice or sign-in action. Start discovery with a small curated catalog. Add provider detection through supported local client interfaces and verify unattended-use support separately. Publish the Sagitta skill and stdio MCP server. Both invoke the CLI and return the same draft actions. | A compatible agent receives a prerequisite action, the user completes it, and the agent resumes the same draft through either integration. A stale decision cannot overwrite a newer revision. |
| 5. Web, installation, and service startup | Add a loopback Web dashboard started from the CLI, with task CRUD, scheduling controls, active run cancellation, history, and the tool catalog and provider management. Reuse the core's review and registration operations. Add browser sessions and release packaging. Installers register or refresh the per-user service and wait for the socket. The native desktop app is deferred. | A standalone CLI installation registers the service and CLI commands work immediately. CLI, Web, and agent clients see the same task state, approved versions, and history. The service keeps running after clients close. |

## Entry-point readiness

Start from a clean installation and from an upgrade. Use the same
review-request task to verify the core lifecycle across supported entry
points. Create or continue a draft, resolve setup issues, review effects,
trial the workflow, approve it, and find the approved version and run
history. Show the current task or draft ID, the reason an action is
blocked, and the next action where it can be taken. A handoff must retain
the draft ID and use its latest revision when the user resumes from another client.

| Entry point | Acceptance |
| --- | --- |
| Installer and CLI | A clean install registers the service through the OS service manager and the socket responds before the installer exits; CLI read/write commands immediately return results, with empty lists on a fresh install. If registration fails, the installer warns, prints the exact manual command and `sagitta service status`, and keeps the CLI installed. Discover providers, preview and apply routes, then complete the draft lifecycle from documented commands. Inspect, run, pause, resume, and cancel a task through the CLI. Upgrading preserves tasks, approvals, schedules, and history. |
| Web dashboard | Open the dashboard from a clean install. Complete provider setup, resume the original natural-language draft, review permissions and tool proposals, trial and approve, and find and manage the task and its runs. Verify that missing dependencies and stale revisions give a usable next action. A first-run Web acceptance run covers discovery, preview, apply, replanning and trial in the dashboard with a discoverable account. From the Tools and Providers pages, view and publish tools, add, edit and remove providers, and save routes and roles without echoing inline tokens. |
| Agent skill | Install and load the skill in Codex and TRAE. Use its CLI instructions to complete a draft, handle a missing prerequisite, and inspect the ensuing run. Show the exact workflow and effects before asking for approval. Test the instructions in a real agent session as well as the CLI calls they describe. |
| Sagitta MCP server | Register the server in Codex and TRAE, discover its tools, and complete a draft and run inspection. Cover missing prerequisites, stale revisions, and explicit approval for trials with external effects. Fill gaps that interrupt the core lifecycle, including detailed task and run inspection. |
| Native desktop app | Deferred; removed from near-term entry-point acceptance. The original checks (attach to or set up the service, open the shared Web workflow surface, find tasks, and leave scheduled runs active after the app closes) are already satisfied by installer service registration plus a browser bookmark to the Web dashboard. |

For shared-state acceptance, create and review a draft in one client,
inspect the same approved version from another, and close the clients
before the scheduled trigger. Reopen a client and confirm it can find
the same task and completed run. Check that a stale draft revision
cannot change a newer definition and that a trial cannot produce an
external write without explicit confirmation for the reviewed revision.
Use an isolated service and fixture data for these checks.

On the merged #30 build, automated tests and the isolated macOS package
smoke test passed. A cross-client smoke test submitted a draft over MCP,
registered it over the dashboard's HTTP surface, closed both clients,
and found the scheduled result through the CLI with zero model calls.
On December 1, 2026, a Chrome acceptance run started with an empty Sagitta
data directory and no saved routes. Using a real Codex sign-in, the draft page
discovered eight models, previewed and applied both routes, and returned to
draft `d_f0a1a211a556` in Ready for Review. The browser trial of a single
`result.log@1` step succeeded with zero runtime model calls.

On December 1, 2026, real Codex sessions exercised the installed Skill and
the stdio MCP server against isolated Sagitta data. Both surfaced the missing
Fetch dependency with installation choices and a recheck or decline action.
Both declined installation, continued the same draft as a manual logging
fixture, trialed and registered it, and inspected a successful run with zero
model calls. The MCP session used `task_show`, `task_run`, and `run_show`
with Codex's normal approval flow for the manual run.

On December 7, 2026, a TRAE session exercised the installed Skill against isolated Sagitta data on Windows. It created a draft, asked for Fetch, rechecked while the program was still missing, then installed Fetch into a private virtual environment and rechecked successfully. It planned and submitted a workflow, hit the write-confirmation gate, trialed with explicit approval, registered the task, ran it, and inspected the run with zero model calls. Registering an old revision returned `stale_revision`. The MCP server entry was registered in the client configuration and returned its tool list and task state over stdio. This environment resolves every host to a non-public address, so the Fetch server refused live requests and the accepted trial used a `result.log` fixture.

On December 9, 2026, a fresh TRAE chat called the Sagitta MCP tools through the registered server against the isolated data directory, with v0.3.4 installed. `task_list` returned the existing `morning-news-log` task, so the tool call reached the service and its state. TRAE did not show a per-call approval prompt for these read-only tools; the client decides whether to confirm a call, and Sagitta only supplies the tool annotations.

Native desktop acceptance is deferred; installer service registration plus a browser bookmark to the Web dashboard already covers the original background-execution check.

### Next implementation slice

1. Use the isolated lifecycle check as the baseline for entry-point
   acceptance. Record interactive checks separately from automated CLI,
   Web handler, package, and MCP protocol checks.
2. The Skill lifecycle and the MCP stdio entry point are verified in TRAE,
   including tool calls from a fresh chat against isolated data. Native
   desktop validation is deferred.

## Later routing milestones

The priority is the complete core workflow lifecycle across entry points.
Model profiles and evaluation are follow-on work to improve routing.
See [the routing architecture](architecture.md#planned-task-aware-routing-and-workflow-subagents)
for the role boundaries.

**6. Model profiles and evaluation**

- Keep account discovery as the source of truth for which exact model IDs
  can be used. Add model profiles keyed by provider type and exact model ID.
  Record capability and lifecycle claims, pricing or allowance by access
  method when documented, source, and date checked. Represent unknown and
  stale facts explicitly. When a refresh is needed, a bounded lookup can
  retrieve official sources using public model IDs. Core keeps account
  details, credentials, and task inputs out of lookup requests.
  The profile store, the `sagitta model profile` commands, the bounded
  official-source lookup, and the local fixture comparison are in place.
- Create versioned fixtures for workflow planning, structured extraction,
  and ambiguous review judgments. Define scoring before running the
  comparison. Measure workflow validity and permission fit, first-pass
  schema validity, task accuracy, latency, and reported token usage. Report
  price estimates only when both pricing and usage are known.
  `sagitta model evaluate` applies deterministic checks to the bundled
  fixtures or to a fixture folder and labels the report as shortlist
  evidence.
- **Acceptance.** A documented local command compares eligible models on
  the same fixtures and produces an inspectable report with model IDs,
  fixture version, scores, and usage. Offline checks cover current, stale,
  and missing profiles and confirm a profile cannot introduce a model
  unavailable to the account. Trial with the available live providers and
  label fixture-based provider runs separately. Route recommendations cite
  the evidence they used and retain the existing route if evidence or
  validation is insufficient. The local command and its offline checks are in
  place; a live-provider trial and route recommendations from this evidence
  remain.

**7. Model routing by step requirements**

- Let a workflow declare the capability a model step needs. The runner
  maps that requirement to an ordered list of eligible account and model
  pairs. Keep explicit provider choices and preserve current default
  routes for workflows that omit the requirement. A retryable provider
  failure can advance down that order. Quality escalation requires a
  condition the approved workflow allows and the runner can check.
- **Acceptance.** A single fixture workflow reaches two model steps with
  different requirements and selects the expected routes. An unavailable
  target follows the approved fallback order. A failed quality check
  escalates only when declared. Logs show the selected model, route, and
  reason. Previously approved workflows preserve their routing behavior.

**8. Bounded workflow subagents**

- Start with one review workflow where independent items need separate
  judgments. Let the workflow declare the split, allowed read operations
  and pinned skill resources, a per-child output schema, bounds on child
  count and concurrency, and time and model-call budgets. Cap tokens
  where supported and account for them when reported. Core scopes and
  mediates child tool calls. Fixed code validates and aggregates outputs,
  then the workflow controls any approved write.
- **Acceptance.** A fixture with independent review items produces a
  validated aggregate with a per-child record of inputs, selected model,
  usage when reported, and outcome. Undeclared tools and writes are denied.
  Exhausted budgets and cancellation stop new child work. The workflow
  handles partial failures according to its declared policy without
  committing incomplete task state or triggering dependent writes.

### Regression gate for entry-point and routing work

Run the review-request fixture covering an empty source, explicit
requests, and a quiet rerun. These paths must succeed with no Runtime
provider configured and record zero model calls. When an ambiguous
comment reaches the model step, verify that only the prompt, resolved
declared inputs, and output schema reach the model. New routes and
subagents apply only to steps the workflow actually reaches.

## Runtime behavior to verify

- Store approvals against the runnable content. Code, action or permission changes require a new approval. A schedule-only edit keeps the existing approval. Active runs keep the version they started with.
- Claim scheduled executions in a transaction. Record timer overlap skips and handle missed timers according to policy. Persist source cursors, received IDs, and run claims together. Empty polls create no runs. A duplicate listener delivery after restart creates no new run. Events received during an active run are queued; a run that fails before any write step returns its events to the queue, up to three attempts. Mark unfinished runs interrupted and avoid replaying actions whose effects may already have occurred.
- Commit task state changes on success. For external writes, use integration idempotency where available and retry only operations known to be safe to repeat. A cancellation prevents later steps and should report whether an external action had already begun.
- Validate model-step output before passing it downstream. Retry once on schema failure, then fail the step if it still does not validate. Log version, step outcome, timing and usage without logging credentials.
- Verify that generated code can reach only declared files, network hosts, and integrations. Reject the code step when platform isolation is unavailable.

## Completed first implementation slice

1. Define the workflow JSON format and a small fixture-based workflow.
2. Add SQLite persistence, run records, and a foreground service with a Unix socket.
3. Implement CLI commands to register the fixture workflow, run it, and inspect its result.
4. Add cron and restart tests, then verify that a per-user launch agent can run the same workflow after the CLI exits.

This slice established the execution model and its acceptance test before adding a planner and other interfaces.
