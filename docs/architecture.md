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

| Command | What it installs |
| --- | --- |
| `sagitta install web` | Turns on the [web dashboard](#web-dashboard), which the background service serves, and opens it in the browser. |
| `sagitta install skills` | Copies the Sagitta skill into the skills folder of each chosen agent, such as Claude Code or Codex. |
| `sagitta install mcp` | Registers `sagitta mcp serve` as an MCP server in each chosen agent's configuration. |

- **Choosing agents.** `install skills` and `install mcp` detect the agents installed on the device and ask which ones to set up. `--agent <name>` picks them without asking.
- **Removing a layer.** `sagitta uninstall <component>` reverses it, and `sagitta status` lists what is installed and where.
- **Keeping versions in step.** The skill describes CLI commands, so upgrading the CLI also refreshes every installed copy of the skill.
- **The desktop app** sets up the base layer on first run if it is missing. Its settings call the same install commands.

## Web dashboard

The web dashboard shows registered tasks, approved versions, and run history. It can pause or resume a schedule, run the currently approved workflow on demand, and request cancellation of an active run through the same core operations as the CLI. Workflow creation and edits use the CLI or agent review and approval flow.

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

## Compile a task

The planner turns a natural-language request into a trigger, inputs to collect, decisions to make, and actions to take. It checks the tool registry for the required capabilities. When a capability is missing, the core can discover candidates and return a request to install, configure, or authorize one. See [Task creation and user interaction](task-creation.md).

The planner uses existing tools where they cover the requirements and generates executable code to fill gaps. Code specific to one task stays in that workflow. It captures the relevant parts of skills as workflow rules, scripts, or instructions for a particular model step. A skill dependency can also reference companion scripts or resources needed by the runner.

During planning, Sagitta can identify a part of the generated code with a clear purpose and likely use in other workflows. It can extract that code, define its inputs, outputs, and dependencies, and propose it as a reusable tool. Once the user approves it, the current workflow and future workflows can call it. See [Task management and tool catalog](task-management.md#reusable-tools).

A saved workflow is versioned. Each version describes:

- Its trigger and schedule, including a time zone where applicable, and its policies for missed triggers and overlapping runs.
- Its steps, data flow, conditions, and tool dependencies, with the version of each reusable tool it calls.
- Each model step's input, output schema, and provider selection or routing rule.
- The permissions its code needs: network hosts, file paths, and integrations whose credentials it uses.
- Actions that can write data or send notifications, and the authorizations those actions require.

## Trust and authorization

Generated code runs without anyone watching, so what it may do is fixed at review time:

- **Declared permissions only.** Each code step runs in an isolated process that can reach only the hosts, file paths, and integrations its workflow version declares. Other access is denied, and the denial appears in the run's step log.
- **Approval covers one version.** Registering a workflow shows the user its generated code, its permissions, and its write actions, such as sending a notification or merging a PR. The approval is recorded against that workflow version. A change to the code, permissions, or write actions creates a new version that needs approval before it runs. A change only to the schedule does not.
- **Revocable grants.** Users can revoke a workflow's authorization or an integration's connection at any time. Later runs that need it fail with a clear reason instead of running partially.

## Run a task

The background service starts the saved workflow when its trigger fires. The runner loads the approved version's dependencies and executes the steps in order according to their conditions. Code can collect inputs, compare state, branch, and take action. Workflows can contain zero, one, or multiple model steps.

- **Model steps.** The runner sends the defined input to the selected provider and checks the output against the step's schema. If the output does not match, the runner retries once with the validation error included. A second mismatch fails the run. Later steps never see output that did not pass the check.
- **Task state.** A workflow can keep a small key-value state between runs, such as the IDs of reviews it has already seen. The runner saves state changes only when the run succeeds, so a failed run does not mark items as handled.
- **Failures.** Each step has a timeout. Steps marked as safe to repeat are retried on transient errors such as network failures or rate limits. Other failures end the run.
- **Missed triggers.** If the machine was asleep or the service stopped when a trigger was due, the service runs the task once on resume, however many times it was missed. A task can choose to skip missed triggers instead.
- **Overlapping runs.** If a trigger fires while the task's previous run is still active, the new run is skipped and recorded as skipped.

Each run records the workflow version it used, its outcome, the steps it reached, and the model steps that ran with their token usage. Users can inspect the same run through any entry point.

## Providers and integrations

The core can discover supported local model clients and check their sign-in status through supported interfaces. Users can also configure providers explicitly. Workflow authoring and runtime model steps can use different providers. A provider used for runtime steps must allow unattended use under its terms. If it is signed out or unavailable when a run needs it, that step fails with the reason unless the workflow's routing rule names a fallback. Credentials stay with their integration or credential store.

Sagitta works with MCP in two directions. Its outbound MCP client calls external tools needed by workflows. Its inbound MCP server exposes Sagitta task operations to external agents through the CLI. All clients use the same task and authorization state.
