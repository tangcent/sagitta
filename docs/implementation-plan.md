# Sagitta implementation plan

Sagitta is in stage 4. The first milestone is a macOS CLI that turns a natural-language request into a reviewable workflow, saves an approved version, and runs it on schedule after the CLI exits. The runner measures model calls and token usage so we can verify the benefit of planning up front.

## Current status

Stages 1 and 2 are in place. Model steps have been checked against the live DeepSeek API: the first workflow's ambiguous comment was summarized in one call (184 input, 35 output tokens), and the next run made none. The Claude provider has been checked only against a local stand-in.

**Stage 1 — runtime and task management**

- Workflow JSON format with typed operation inputs and outputs, references to earlier results, conditions, pinned operation versions and explicit model steps whose output is checked against a JSON Schema subset ([internal/workflow](../internal/workflow)).
- SQLite storage with migrations, a service on a Unix socket in a private directory, and CLI commands to review, create, list, show, edit, pause, resume, delete, run now, cancel and inspect history.
- Cron triggers with a time zone, one catch-up run or a recorded skip for missed triggers, recorded overlap skips, and runs left unfinished by a stopped service marked interrupted without replay.
- `sagitta service install` runs the service as a per-user launch agent. Checked on macOS: after the CLI exited, the agent ran the first workflow on schedule, and launchd restarted it after its process was killed.

**Stage 2 — natural-language planning**

- `sagitta draft create "<request>"` stores a draft. By default the calling agent session plans it: the draft comes back as `needs_input` with a `plan` action, `draft brief` gives the session the request, conversation, catalog, sources and workflow format, and `draft submit` hands back the workflow. Sagitta validates it like any planner output. With a planner provider configured, the service plans instead, and a question comes back as `needs_input` with a `choose` action. Either way a finished plan is `ready_for_review` with the trigger, steps, effects and pinned operations. Every draft response carries `draft_id`, `revision`, `state`, `next_action` and `summary`. `draft answer`, `draft test` and `draft register` continue the same draft. A call with an old revision is rejected and returns the current draft. Drafts expire after 14 days without changes.
- `--task <task>` starts a draft from a registered task's current version. Registering it goes through the same edit path, so a schedule-only change keeps the approval.
- The planner may use only catalog operations and registered sources (`sagitta source add`). Its output is a validated workflow. The service planner gets its invalid output back with the errors, up to three attempts. An agent session gets the problems from `draft submit` and the draft is left unchanged. The draft records service planner calls and tokens.
- Model providers are configured with `sagitta provider set`, as DeepSeek (`--type deepseek`) or Claude (`--type anthropic`). The first provider runs model steps. A provider plans only when set with `--planner`. Credentials are stored as references (`env:NAME`, `keychain:SERVICE`, or the SDK's own lookup), never as values.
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
- `draft test` runs the workflow once from empty task state and stores nothing. Its model steps do call the runtime provider.
- Go 1.26, because the pure-Go SQLite driver (`modernc.org/sqlite`) needs it.

**Stage 3 — generated code and reusable tools (done)**

- The isolated code runtime is in place ([internal/coderun](../internal/coderun)), and workflows can use it through `code` steps: JavaScript with an output schema and a permission list. Validation parses the code without running it and checks that its permitted operations exist at a pinned version. Review shows each code step's full source, what it may reach, and an effect that is the strongest its permissions allow. The approval covers the source and permissions together, so changing either needs a new approval. Runs record every host call, refused ones marked, and the code's console output. The planning guide describes code steps, so agent sessions and the service planner can write them.
- Reusable tools are in place ([internal/tools](../internal/tools)). A tool is approved, versioned code with typed inputs, an output schema and its own permissions. Each version is immutable and appears in the operation catalog as `name@version`, so workflows pin it, `ops list` and `tool list|show` show it, and later drafts find it in the brief. An agent session can propose new tools with the workflow that first uses them (`draft submit --tool`). Review shows each new tool's code and permissions, and registering the draft publishes the tools and approves them with the workflow. `tool create` publishes one directly.
- Tests verify the stage 3 criterion for tools: one workflow creates a tool, another reuses that version, and after a second version is published a schedule-only edit keeps the first version pin and its approval.
- The CI-polling and merge example is in [examples/ci-merge](../examples/ci-merge): two tools, `github.pr_status` (read) and `github.merge` (write), and a workflow that polls a pull request every five minutes and merges it once every check passes on its current head commit. Tests run it against a fake GitHub ([internal/testutil/fakegithub.go](../internal/testutil/fakegithub.go)): it waits while checks are missing or running, reports a failing commit once rather than on every poll, does not merge when the head moves between reading the checks and merging, merges at the checked commit once the new head passes, does nothing after merging, and fails the run without merging or changing state when GitHub returns an error. No run makes a model call.
- A code step is JavaScript that defines `main(input)` and returns a JSON object. It runs in a separate worker process, which is the `sagitta` binary itself. The code's only way out is through host calls that the service checks against the step's declared permissions: `sagitta.fetch` reaches only the declared HTTPS hosts, redirects included; `sagitta.readFile` reads only within the declared paths, after resolving `..` and symlinks; `sagitta.op` calls only the declared registered operations. A refused call throws in the code, and every call, refused or not, is recorded with the step.
- Tests show each kind of undeclared access is denied. They also show that code which escaped the interpreter still could not read the home folder or a declared path directly, write a file, connect to the network, look up DNS or start a program. With the sandbox turned off, the same test fails on every one of those.

Decisions made while implementing:

- Code steps are JavaScript in goja, a pure-Go interpreter embedded in the binary. It has no file, network, timer or module access of its own, so the host calls are the only way to reach anything, and nothing extra has to be installed. Agent sessions write JavaScript well.
- The worker runs under `sandbox-exec` with a deny-by-default profile. The profile allows only reading the worker binary, the system libraries and the dyld cache, listing `/`, reading sysctl values, and signalling itself. `sandbox-exec` is deprecated but still ships with macOS. Where it is missing, and on other platforms, code steps are refused rather than run without isolation.
- Permission checks happen in the service, not the worker, so the worker is never trusted. File reads in the service are safe from symlink swaps because the code cannot create files or links.
- Listing an operation in a step's permissions allows it with any input. The operation's own effect (read, write, state) is what review shows.
- Hosts are declared as `hosts` (GET and HEAD only, shown as a read) or `write_hosts` (any method, shown as a write), so review can tell polling an API from changing something through it.
- Operations a code step calls share the run's state and results, like operation steps, so state they change is committed only when the whole run succeeds.
- A tool version is approved when it is published, separately from the workflows that use it, and a workflow's approval covers the pinned tool versions it names. Because versions never change, approving a workflow once is enough.
- Publishing content identical to the latest version returns that version instead of adding a copy. A draft whose proposed tool would get a different version at registration, because someone published that name meanwhile, is refused and goes back to review.
- Tool names are `group.name` and cannot reuse a built-in operation's name. `safe_to_repeat` cannot be set on a tool that writes.
- A tool's host calls are recorded with the workflow step that called it.
- Only agent sessions propose tools for now; the service planner's reply has no place for them.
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
- The agent entry points are in place. `sagitta mcp` is a stdio MCP server ([internal/mcp](../internal/mcp)) whose tools cover the draft loop (`draft_create`, `draft_brief`, `draft_submit`, `draft_answer`, `draft_recheck`, `draft_test`, `draft_register`, `draft_show`), connections, tasks and runs. Each tool call runs the CLI with `--json` and returns its output as the tool's structured result. The Sagitta skill ([skills/sagitta/SKILL.md](../skills/sagitta/SKILL.md)) tells an agent how to drive the same loop with the CLI directly. `sagitta install skills` writes the skill into an agent client's skills folder, and `sagitta install mcp` prints the commands that add the server to Claude Code and Codex.
- A test checks the stage 4 exit criterion with the real binary and service against the fake GitHub ([cmd/sagitta/agents_test.go](../cmd/sagitta/agents_test.go)). Over MCP, the agent plans a draft and gets a `sign_in` action. The user signs in with the CLI, and the agent rechecks and registers the same draft, whose run merges the pull request. The user then signs out, and the same loop runs again through the CLI the way the skill describes. On both paths a recheck with an old revision is refused with `stale_revision` and the current draft. The token never appears in the run record or the service log.
- Next: outbound MCP tools and CLI integrations as workflow capabilities, `install` and `choose` actions when one is missing, and provider detection.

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

## First workflow

"Every five minutes, check my configured source for new review requests. Log explicit requests directly, summarize ambiguous comments, and remember what was handled."

Start with a registered, read-only fixture source. Use the same workflow to verify three cases: no new items produce zero model calls, explicit requests are handled by fixed steps with zero model calls, and an ambiguous comment invokes one model step on a successful first response. A subsequent run with no further changes makes zero model calls. The initial destination is a local result in run history. A live GitHub source and Lark notification can exercise the same workflow after their integrations and approvals are in place.

## Proposed technical baseline

- Use Go for the CLI and background service, SQLite for local state, and a Unix domain socket in a user-private directory for CLI-to-service calls. Start the service in the foreground during development and use a per-user launch agent for the macOS installation.
- Store versioned, validated workflow definitions as JSON. Start with ordered steps, typed input and output, references to earlier results, conditions, registered operations, and explicit model calls. A version pins its reusable tool dependencies. Storing a workflow once is the boundary between planning and execution.
- Keep workflow drafts, approved versions, schedules, runs, and reusable tool versions in the service. The CLI emits human-readable output or structured JSON. The draft response carries a draft ID, revision and next action so an agent can ask a user a question and continue the same draft.
- Define provider and tool interfaces around the operations the first workflow needs. Use a configured model API and a fake provider for tests. Keep credentials with the provider or integration and store references in workflow definitions. Record actual provider-reported tokens when available and show unavailable usage as unknown.

## Implementation sequence

| Stage | Scope | Exit criteria |
| --- | --- | --- |
| 1. Runtime and task management | Implement the workflow format, SQLite storage and migrations, registered fixed operations and the CLI-to-service contract. Start with manually defined workflows. Add create, list, inspect, edit, pause, resume, delete, run now, cancel run, and run history. Include cron with a time zone, overlap handling, missed triggers, and launch agent setup. | A fixed workflow runs on schedule across service restarts with no model provider. Pause, cancellation and deletion have distinct effects. History remains after deletion. |
| 2. Natural-language planning | Add one configured model provider and persist drafts. Turn the request into a trigger, collection, decisions and actions using catalog operations. Add the review and registration path and schema-validated runtime model steps. Show model calls and usage per run. | Run the first workflow from a natural-language request. Review shows the trigger, steps and effects before registration. Verify the zero-call and model-call paths and prove that a scheduled run never calls the planner. |
| 3. Generated code and reusable tools | Let the planner generate task-local code and propose extracting a standalone operation with an input/output schema, dependencies and permissions. Start with one code runtime and a controlled way to invoke registered capabilities. Review the code and its allowed effects before activation. Add a catalog for inspecting reusable versions and finding them from future drafts. | Sagitta creates a reusable tool from one workflow, another workflow reuses that version, and edits preserve existing version pins. Verify the CI-polling and merge example against a fake GitHub capability, including failure and head-change cases. |
| 4. Integrations and agent entry points | Implement registered outbound MCP tools, selected CLI integrations and support for installed skill resources. When a capability or connection is missing, return a structured install, choice or sign-in action. Start discovery with a small curated catalog. Add provider detection through supported local client interfaces and verify unattended-use support separately. Publish the Sagitta skill and stdio MCP server. Both invoke the CLI and return the same draft actions. | A compatible agent receives a prerequisite action, the user completes it, and the agent resumes the same draft through either integration. A stale decision cannot overwrite a newer revision. |
| 5. Web, desktop, and installation | Add a loopback Web dashboard started from the CLI, with task CRUD, scheduling controls, active run cancellation, history, and all tool catalogs. Reuse the core's review and registration operations. Add browser sessions and release packaging. Build the desktop app on the same core. | A standalone CLI installation registers the service. CLI, Web, desktop, and agent clients see the same task state, approved versions, and history. The service keeps running after clients close. |

## Runtime behavior to verify

- Store approvals against the runnable content. Code, action or permission changes require a new approval. A schedule-only edit keeps the existing approval. Active runs keep the version they started with.
- Claim scheduled executions in a transaction. Skip overlaps and record them. Support one catch-up run after downtime by default and an option to skip missed triggers. Check time-zone behavior and restart recovery. Mark unfinished runs interrupted on restart and avoid automatically replaying an action whose effect may already have occurred.
- Commit task state changes on success. For external writes, use integration idempotency where available and retry only operations known to be safe to repeat. A cancellation prevents later steps and should report whether an external action had already begun.
- Validate model-step output before passing it downstream. Retry once on schema failure, then fail the step if it still does not validate. Log version, step outcome, timing and usage without logging credentials.
- Before enabling generated code, demonstrate that its runtime enforces declared file access, network access and integration permissions. If platform isolation is unavailable, reject the generated code step. Keep generated code out of the early runner while this capability is being verified.

## First implementation slice

1. Define the workflow JSON format and a small fixture-based workflow.
2. Add SQLite persistence, run records, and a foreground service with a Unix socket.
3. Implement CLI commands to register the fixture workflow, run it, and inspect its result.
4. Add cron and restart tests, then verify that a per-user launch agent can run the same workflow after the CLI exits.

This slice establishes the execution model and the main acceptance test before adding a planner or another interface. Go, SQLite, macOS-first delivery, and the fixture-based first workflow are proposed implementation choices.
