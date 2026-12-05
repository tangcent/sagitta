# Architecture

Sagitta Core owns task definitions, tool and provider configuration, scheduling, runtime state, and execution history. The desktop app, the web dashboard, and the CLI share the same core state and operations. The CLI can be installed on its own, with setup registering the core as a user-level background service. The service owns the schedule and can run after the desktop app, CLI, or originating chat closes.

```mermaid
flowchart LR
    App["Desktop app"] --> Core["Sagitta Core"]
    Browser["Browser"] --> Dashboard["Web dashboard (served by the core)"]
    Dashboard --> Core
    Terminal["Terminal"] --> CLI["Sagitta CLI"]
    Agent["Agent (e.g., Claude, Codex)"] --> Skill["Sagitta skill"]
    Agent --> MCP["Sagitta MCP server"]
    Skill --> CLI
    MCP --> CLI
    CLI --> Core
    Core --> Drafts["Task drafts and saved workflows"]
    Core --> Runtime["Scheduler and workflow runner"]
    Core --> State["Task state and execution history"]
    Core --> Providers["Model providers"]
    Core --> Tools["Tools and integrations"]
```

The MCP server calls the CLI instead of the core directly, so argument handling, output format, and authorization checks have one implementation. The core's own interface stays private to Sagitta's clients.

## Installation layers

The CLI and the background service form the base layer. The install script and the desktop app both install it. Every other component is an optional layer that the CLI installs and removes:

The base layer is registered with the host's user-level service manager through
`internal/servicemgr`. Its `Manager` interface exposes install, uninstall,
restart, status, definition and log-path operations on all three platforms:

| Platform | Backend | Definition |
| --- | --- | --- |
| macOS | launchd launch agent | per-user plist |
| Linux | systemd user unit (`systemctl --user`) | `~/.config/systemd/user/<label>.service` |
| Windows | Task Scheduler logon task (`schtasks`) | task XML in the data directory |

All three run `sagitta serve --home DIR` as the current user and restart it if
it stops. `sagitta service install`, `uninstall`, and `status` go through this
abstraction, and `service plist` prints the definition for the current platform
without installing it. `sagitta update` replaces the executable in place and
asks the same manager to restart a registered service. The JSON output reports
`kind`, `definition` and the
registered state as `service_registered`, so clients can describe the backend
in a platform-neutral way; the earlier `launch_agent_loaded` and `plist` keys
are kept alongside them. On Linux and Windows the service is started with
`--log-file DIR/logs/service.log`, the file launchd already writes on macOS.

| Command | What it installs |
| --- | --- |
| `sagitta install web` | Turns on the [web dashboard](#web-dashboard), which the background service serves, and opens it in the browser. |
| `sagitta install skills` | Writes the Sagitta skill to the shared `~/.agents/skills` folder and links it into every detected client that does not read that folder. `--dir` installs into another client's folder instead. |
| `sagitta install mcp` | Prints the commands that register `sagitta mcp` as an MCP server in Claude Code, Codex and TRAE. |

- **Choosing a folder.** The shared `~/.agents/skills` folder is the canonical copy for agents that read it. Clients that do not read it keep their own skill folders, so `install skills` links each detected one to the shared copy; when the platform refuses directory links, such as Windows without Developer Mode, it copies the skill instead. Detection covers Claude Code (`CLAUDE_CONFIG_DIR`, `~/.claude`), TRAE (`~/.trae-cn`, `~/.trae`), WorkBuddy (`~/.workbuddy`), Kiro (`KIRO_HOME`, `~/.kiro`), Devin Desktop (`~/.config/devin`), Windsurf (`~/.codeium/windsurf`) and Antigravity CLI (`~/.gemini/antigravity-cli`). `--dir` writes a plain copy into another client's folder.
- **Removing a layer.** `sagitta uninstall <component>` reverses it, and `sagitta status` lists what is installed and where.
- **Keeping versions in step.** The skill describes CLI commands, so upgrading the CLI also refreshes every installed copy of the skill.
- **The desktop app** sets up the base layer on first run if it is missing. Its settings call the same install commands.

## Web dashboard

The web dashboard shows registered tasks, approved versions, and run history. It can pause or resume a schedule, run the currently approved workflow on demand, and request cancellation of an active run through the same core operations as the CLI. The dashboard can also create and edit drafts through the same review and approval flow as the CLI.

The background service serves the dashboard itself, so there is no separate server to start or keep running. It is off until installed. After that, it is available at a fixed loopback address whenever the service runs.

**Turning it on.** The install script offers the dashboard along with the other optional components. Users who skip it can run `sagitta install web` later. The CLI manages it at any time:

| Command | Effect |
| --- | --- |
| `sagitta install web` | Turns the dashboard on and opens it in the browser. |
| `sagitta web open` | Opens the dashboard with a new sign-in link, for a browser that is not signed in yet. |
| `sagitta uninstall web` | Turns the dashboard off and signs out every browser. |

An agent can run the same commands, but asks the user before turning the dashboard on. A user can also open the dashboard from the desktop app, or return to it through a bookmark.

**Access.** Loopback alone does not keep out other local processes or web pages, so the dashboard:

- Admits a browser only through a one-time sign-in link issued by the CLI, the desktop app, or an agent. The link sets a long-lived session cookie (`HttpOnly`, `SameSite=Strict`), so later visits and bookmarks work without a new link while the service is running. Sessions are kept in memory and end when the service stops. A browser without a session sees a page that explains how to get a link.
- Requires the dashboard's exact `Host` on every request and a matching `Origin` on action requests. State-changing actions use authenticated, same-origin POST requests.
- The design calls for listing and signing out individual browsers in settings.

## Model routing, planning, and execution

Sagitta uses models at three points. Each point produces a result that Core can
validate and hand to the next stage.

| Role | When it runs | Input | Output |
| --- | --- | --- | --- |
| Model routing planner agent | Provider initialization or reconfiguration | Account model inventory and the needs of each role | Ordered provider and model pairs for workflow planning and runtime, with reasons |
| Workflow planner agent | A user creates or changes a task | User request, available tools, sources, and the existing workflow on edits | A question or a draft workflow and any reusable tool proposals for review |
| Model step | An approved workflow reaches a step that calls a model | Step instructions, resolved inputs, and an output schema | A structured result for later steps |

```mermaid
flowchart TD
    Catalog["Account model discovery"] --> Routing["Model routing planner agent"]
    Routing --> Settings["Saved planner and runtime routes"]
    Settings -->|Planner route| Planner["Workflow planner agent"]
    Request["User request"] --> Planner
    Planner --> Draft["Validated draft workflow"]
    Draft --> Approval["Review, test, and approve"]
    Approval --> Manager["Core task manager"]
    Trigger["Task trigger"] --> Manager
    Manager --> Runner["Workflow runner"]
    Runner -->|Fixed operation or code step| Program["Deterministic collection, filtering, or action"]
    Program -->|Step output| Runner
    Runner -->|Step instructions and resolved inputs| ModelStep["Model call"]
    Settings -->|Runtime route| ModelStep
    ModelStep -->|Structured result| Runner
    Runner --> History["Run history and task state"]
```

Core owns the model inventory, saved routes, workflow validation and approvals,
scheduling, permissions, tool calls, and run state. Model calls provide
judgment at the points shown above. The workflow runner can complete a run with
zero model calls if the approved workflow only uses deterministic steps or
skips its model steps.

### Current routing and handoffs

- **Initialize the routes.** `sagitta provider inventory` lists the accounts and
  models the service can discover. `sagitta provider init` chooses a model from
  that inventory using a fixed preference and asks it for two ordered lists.
  The routing planner receives candidate metadata, including account names and
  model IDs. Credentials and task content stay with Core. Core verifies that the
  proposed pairs are in the inventory and that each list covers the eligible
  provider types. `sagitta provider init --apply` saves both lists together.
- **Plan a workflow.** The service-side planner uses the planner route. An
  external agent using the skill or MCP can also prepare a draft from the same
  planning brief. Both paths use the same validation for workflows and reusable tool proposals.
  Core keeps proposed tools in the draft until the user approves registration.
- **Run a model step.** The workflow runner makes a bounded model call.
  A step can name a provider account or use the service's default runtime
  route. Explicit routes can cross provider types
  and run in order until a provider responds. Retryable provider failures,
  such as rate limits or an unavailable service, advance to the next target.
  Cancellation and request rejection stop the call. The runner validates the
  response against the step's schema before handing it to later steps.
- **Inspect the result.** The saved routes are service settings. An approved
  workflow records its steps and any provider it explicitly names. With an
  explicit route, draft and run history can show which provider and model
  answered. The routing planner is called during initialization. Scheduled runs
  use the saved order.

### Planned task-aware routing and workflow subagents

1. **Give routing decisions better evidence.** Describe the requirements of
   workflow planning, routine runtime steps, and complex runtime judgments
   separately. Start with models available to the account. Enrich their
   profiles with capabilities, pricing or allowance by access method, and
   lifecycle information from official sources. Record each source and when it
   was checked. A bounded official-source lookup can fill gaps for new models
   or stale entries using public model IDs. Sagitta fixtures can measure
   workflow correctness, first-pass schema validity, task accuracy, and
   latency. Missing evidence remains visible in the ranking reasons.
2. **Choose a route per model step.** The workflow planner declares the
   capability a step needs, and the runner resolves that requirement against
   saved model orders. For example, a PR review workflow can use one model to
   extract filenames and a stronger one to judge whether a comment requests a
   blocking change. Provider failover follows the step's current order.
   Quality escalation can move to a stronger model when the workflow permits
   it and there is a checkable signal, such as missing supporting evidence.
   Schema validation establishes that a response has the required shape.
   Task-specific checks establish whether it meets the step's requirements.
3. **Run declared child tasks with workflow subagents.** An approved workflow can
   declare an input-driven split, such as analyzing review comments separately
   by module, and how to combine the results. The runner starts the required
   number of child tasks within the declared fan-out, time, and cost limits.
   Each workflow subagent gets its child task's inputs, declared permissions,
   and output schema. The runner owns tool authorization and validates child
   results before aggregation. An initial implementation can use read-only child
   tasks and record the selected model and outcome for each child. General
   runtime delegation remains a separate design decision.

See [the implementation plan](implementation-plan.md#provider-initialization-and-agent-roles)
for the provider setup milestones.

## Compile a task

The planner turns a natural-language request into a trigger, inputs to collect, decisions to make, and actions to take. It checks the tool registry for the required capabilities. When a capability is missing, the core can discover candidates and return a request to install, configure, or authorize one. See [Task creation and user interaction](task-creation.md).

The planner uses existing tools where they cover the requirements and generates executable code to fill gaps. Code specific to one task stays in that workflow. It captures the relevant parts of skills as workflow rules, scripts, or instructions for a particular model step. A code step can read pinned companion text resources from a skill through the runner.

During planning, Sagitta can identify a part of the generated code with a clear purpose and likely use in other workflows. It can extract that code, define its inputs, outputs, and dependencies, and propose it as a reusable tool. Once the user approves it, the current workflow and future workflows can call it. See [Task management and tool catalog](task-management.md#reusable-tools).

A saved workflow is versioned. Each version describes:

- Its trigger and schedule, including a time zone where applicable, and its policies for missed triggers and overlapping runs.
- Its steps, data flow, conditions, and tool dependencies, with the version of each reusable tool it calls.
- Each model step's instructions, input, output schema, and optional provider account. The service supplies its default runtime route when the step leaves the provider unspecified.
- The permissions its code needs: network hosts, file paths, and integrations whose credentials it uses.
- Actions that can write data or send notifications, and the authorizations those actions require.

## Model roles and the Core catalog

Core combines built-in operations, registered integrations, and reusable
tools into the operation catalog. Skills are versioned resources exposed
separately in the planning brief. A skill provides instructions or reference
material. An MCP server provides callable operations with schemas and
effects. Installing either makes it available for discovery according to the
role. A workflow's reviewed dependencies and step permissions govern what it
can execute.

| Role | What it receives | What it can return, call, or change |
| --- | --- | --- |
| Model routing planner agent | Candidate provider and model metadata, plus built-in guidance about each role's needs. | Today Core discovers the inventory and supplies it as input to a structured model call. A planned lookup can provide model profiles, fixture results, and official-source evidence keyed by public model ID. Core validates and saves the proposal. |
| Workflow planner agent | Operation names and versions, schemas, effects, sources, relevant skill resources, and the current workflow on edits. Registered MCP operations appear as candidates. | The service-side planner can ask Core to probe a candidate, ask the user to resolve a dependency, or return a workflow and optional reusable tools. An external planning client can use Sagitta's CLI or MCP to read the brief, submit or validate a draft, and request a trial through Core. A draft can reference an operation or ask the user to set up a missing dependency. |
| Model step | Step instructions, resolved inputs, and an output schema. | Returns a structured result. The runner invokes registered tools and MCP operations through workflow steps or declared code permissions. |
| Workflow subagent (planned) | The approved child task's inputs, output schema, and any pinned skill resources, scoped by the child task's declared permissions. | Returns a child task result and can use the tools authorized for that child task through the runner. |

### Discover, propose, and execute

1. **Discover.** The catalog returns descriptors that help a caller decide
   whether a capability fits. An operation descriptor includes its version,
   input and output fields, and effects. MCP launch commands are shown in human
   review and omitted from the planning brief. Revoked MCP operations are
   excluded from discovery. A role can discover a capability
   before its setup prerequisites have been met. Core checks those
   prerequisites when a workflow proposes using it.
2. **Propose in a draft.** The Planner can reference a versioned operation or
   skill and declare the permissions it needs. Core validates references and
   makes dependencies, permissions, and write effects visible in review.
   An unpublished tool is available only to that draft and its trial.
   Draft trials have their own checks. A trial that can write outside Sagitta
   requires an explicit opt-in for the reviewed revision. An MCP server runs
   outside the code sandbox, so Sagitta accounts for a possible write even
   when the server marks the tool read-only.
3. **Execute.** The runner loads the approved workflow version and resolves
   its dependencies. It invokes an operation named by the step, or checks
   a code step's declared permissions before invoking an operation on its
   behalf. Core looks up credentials for the integration. Model steps receive
   the inputs resolved for that step. Workflow subagents will inherit this
   boundary from their child task declarations, with tool calls mediated by
   the runner.

The Planner infers which capabilities a task needs and chooses probes from
the catalog. Core can check a connection, verify a stored skill or a live
MCP declaration, and run an authenticated read-only CLI sample. MCP calls
that execute tool logic go through workflow review and trial. Probe
results describe availability and sample response shape. They keep
credentials and private records out of the planning context.

A workflow can pass arguments chosen by the Planner directly to a read-only
CLI adapter, including arguments computed by a fixed code step. Core
validates the command family and arguments before starting the program.
The approved workflow owns the selection and data flow on subsequent runs.

For example, the Planner can discover a write-capable MCP operation and
propose it in a draft. The review shows the write. After approval, the
runner can invoke it in the step that declares it. A separate read-only
workflow subagent would have access only to the review comments and files
declared for its own child task.

## Trust and authorization

Generated code runs without anyone watching, so what it may do is fixed at review time:

- **Declared permissions only.** Each code step runs in an isolated process that can reach only the hosts, file paths, and integrations its workflow version declares. Other access is denied, and the denial appears in the run's step log.
- **Approval covers one version.** Registering a workflow shows the user its generated code, its permissions, and its write actions, such as sending a notification or merging a PR. The approval is recorded against that workflow version. A change to the code, permissions, or write actions creates a new version that needs approval before it runs. A change only to the schedule does not.
- **Revocable grants.** Users can revoke a workflow's authorization or an integration's connection at any time. Later runs that need it fail with a clear reason instead of running partially.

## Manage triggers and runs

| Component | Responsibility |
| --- | --- |
| Task manager | Owns task and trigger configuration, approval, pause and resume, and run history. Receives trigger events, checks that the event still applies, and claims a run against the current approved workflow version. Applies missed and overlap policies. |
| Trigger source | Detects an occurrence and reports it to the task manager. A source does not execute workflows or choose a workflow version. The background service owns source lifetimes independently of clients. |
| Workflow runner | Executes the already claimed workflow version with its task state. Resolves inputs, evaluates step conditions, runs operations and code, and calls the runtime model only when a model step is reached. |

A trigger event identifies the task, source type, and occurrence time. Poll
and listener events also carry stable item IDs and optional structured
payloads. For a timer, the task's persisted next fire time anchors the claim. A cron event
also reports the latest due occurrence when several intervals were missed. The
manager advances or clears the timer and creates the run or skipped record in
one transaction. If another claim already advanced the timer, no second run is
created. Manual requests are separate occurrences, even for scheduled tasks,
and leave the timer untouched.

| Type | Configuration and behavior |
| --- | --- |
| `manual` | Runs on demand. |
| `cron` | Repeats on a five-field cron expression in an IANA time zone. |
| `at` | Runs once at an explicit RFC 3339 date and time with an offset, such as `2026-12-01T17:00:00-05:00`. A new or rescheduled one-time trigger must be in the future. It has no next occurrence after the claim. |
| `poll` | Checks a source at a fixed interval using a bounded read-only operation or code step. |
| `listener` | Receives named events immediately from a local producer through the private service socket. |

Cron, at, and poll use the same background scheduler. If a cron or
at trigger is handled after its grace period, `catch_up_once` (the default) runs the latest
due occurrence once and `skip` records it as skipped. If another run is
active, the timer is consumed or advanced and the overlap is recorded as
skipped. Time spent paused does not cause catch-up. After a restart, a claimed
run that never finished is marked interrupted. It is not automatically replayed.

Poll checks run independently from the workflow with no model provider and a
fixed timeout. Core rejects writes, task-state mutations, and unsandboxed MCP
operations inside a check. The first successful check establishes a baseline
unless the workflow requests initial events. Each later check submits source
item IDs and an optional cursor. Empty checks advance the schedule and cursor
without starting a run. A failed check retries at the next interval with the
previous cursor. New items found while an earlier run is active wait in a
queue, and the cursor still advances. Polling a snapshot can only detect items that are returned by the
source. Use a cursor or a large enough observation window when events may
arrive while the service is offline.

Listeners receive events from local producers using `sagitta event emit` or
the same private Unix socket. The optional GitHub bridge verifies signed PR deliveries on a dedicated
loopback endpoint and advertises its repository scope to Planner. A reverse
proxy or tunnel provides the public HTTPS endpoint. A paused listener rejects events. An event that arrives
during an active run is queued. Repeating an already received event ID is harmless,
including after restart.

Core persists cursors and received IDs per task and source. The same transaction
records new items as queued and, when no run is active, claims a run for the
queued items against the approved workflow version. The scheduler starts a run
for queued items once the active run finishes. Items are handled when their run
succeeds or is cancelled. If the run fails or is interrupted before any write
step began, its items return to the queue, up to three attempts. After a write
step began, they are not replayed, because the effect may already have occurred.
Editing a trigger so it uses a different source, or deleting the task, removes
the old source's cursor and IDs.
Workflows access the accepted items through `trigger_event.items`. Listener
and poll runs keep those items in local history. Use payloads with only the
fields needed by the workflow.

## Run a task

The runtime entry point is the **approved workflow**. The manager hands a
claimed run to Core's execution path, which loads its pinned version and invokes
the runner to execute each step according to its conditions. Use fixed operations and code for work
that has a reliable rule, including data collection, normalization, filtering,
deduplication, branching, and state updates. Reserve model steps for judgments
the workflow cannot reliably express as rules. A run can make zero model calls. Runtime provider resolution happens only
after a model step passes its condition, so the fixed path can finish with
no runtime provider configured.

When a condition selects a model step, the runner resolves just the inputs
declared for it, pairs them with the step's saved instructions and output
schema, and calls the selected provider. Later steps can use the validated
result in fixed logic. The approved workflow still determines which tool
calls and write actions are possible.

The [review requests example](../examples/review-requests/workflow.json)
shows this split. Fixed operations read the input, filter out items already
handled, and record explicit review requests. The model step receives only
the remaining comments, with instructions to judge whether they ask for
changes and to summarize them. If there are no such comments, the model
step is skipped. Fixed steps record the results and update the handled set.

- **Model steps.** The runner sends the defined input to the selected provider and checks the output against the step's schema. If the output does not match, the runner retries once with the validation error included. A second mismatch fails the run. Later steps never see output that did not pass the check.
- **Task state.** A workflow can keep a small key-value state between runs, such as the IDs of reviews it has already seen. The runner saves state changes only when the run succeeds, so a failed run does not mark items as handled.
- **Failures.** Each step has a timeout. Steps marked as safe to repeat are retried on transient errors such as network failures or rate limits. Other failures end the run.

Each run records the workflow version it used, its outcome, the steps it reached, and the model steps that ran with their token usage and available provider and model information. Users can inspect the same run through any entry point.

## Providers and integrations

Core discovers supported local clients and queries account model catalogs through provider adapters. Users can configure accounts and their credentials explicitly. Planner and runtime defaults follow the [saved model routes](#current-routing-and-handoffs). A runtime provider must support unattended execution. Credentials stay with their integration or credential store.

Sagitta works with MCP in two directions. Its outbound MCP client calls external tools needed by workflows. Its inbound MCP server exposes Sagitta task operations to external agents through the CLI. All clients use the same task and authorization state.
