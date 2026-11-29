# Task creation and user interaction

A request can start in the desktop app, at the CLI, or in an agent conversation. The core stores a draft so any entry point can continue it. Editing a registered task also opens a draft, which starts from that task's current version.

## Create and resume

1. **Describe the task.** The core drafts the trigger, data sources, rules, model steps, and actions.
2. **Resolve prerequisites.** If the draft needs a new skill, MCP server, or other tool, the core says why it is needed and where it would be installed. It can be installed only for Sagitta, or system-wide on the device, where other programs can also use it. If a connection is missing, the core returns the appropriate setup or sign-in action.
3. **Get user input.** The app or CLI can present the action directly. When a request starts in an agent conversation, the Sagitta skill or MCP response gives the agent enough information to ask in the original conversation. The user can approve or decline an installation, choose a candidate, or complete sign-in with the provider.
4. **Verify and continue.** The caller submits the user's decision or asks the core to recheck sign-in using the same draft ID. The core verifies the prerequisite and continues planning or asks for the next decision.
5. **Generate the workflow.** Sagitta writes code for steps that need it and can propose reusable operations as tools for this workflow and future tasks.
6. **Review and register.** The user inspects the generated code, the permissions and write actions it needs, and any proposed reusable tools, and can test-run it. Registering approves that version, as described in [Trust and authorization](architecture.md#trust-and-authorization). The core then schedules it and stores its execution history.

The planner first distinguishes what starts the task from what the workflow
does. It uses a manual trigger for on-demand work, cron for a recurring
schedule, or `at` for a single future date and time. For an external change,
it probes available read capabilities for a bounded `poll`, or chooses a
`listener` when a local producer can deliver the events. When immediate
delivery is requested and only a poll is possible, the planner explains the
delay and offers the choice before saving. See the [trigger
architecture](architecture.md#manage-triggers-and-runs).

Provider sign-in takes place through the service's own authorization flow. The agent needs the action to present and the resulting connection status. The core or the underlying integration handles credentials.

## Draft responses

Every CLI and MCP response about a draft has the same shape, so an agent can act on it without parsing prose:

| Field | Meaning |
| --- | --- |
| `draft_id` | The draft's identifier, used by every later call. |
| `revision` | Increases with each change to the draft. |
| `state` | One of `planning`, `needs_input`, `ready_for_review`, `registered`, `expired`. |
| `next_action` | What the caller should do next. Its `type` is one of `plan`, `install`, `choose`, `sign_in`, `review`, or `none`. `plan` asks the calling agent session to plan the draft itself: read the brief, write the workflow and submit it. It also carries a message to show the user, the options or URL involved, and the call that submits the answer. |
| `provider_guidance` | Optional setup feedback for a draft with model steps. Show each message to the user. When an entry has `codex_path`, ask before using the current Codex login as the default runtime. Pass the unchanged entry to `provider_use_codex` or `sagitta --json provider use-codex <offer.json>` after approval. Explicitly named providers stay pinned. |
| `summary` | A short description of the drafted workflow so far. |

A caller submitting a decision includes the `revision` it last saw. If another entry point has changed the draft since then, the core rejects the call and returns the current draft, so two clients never overwrite each other's answers.

Drafts that are not touched for 14 days expire. Registered tasks are not affected.

## Example

A user asks an agent to check their PRs hourly and send a Lark notification for new review requests. The agent calls the Sagitta MCP server, which invokes the CLI and returns the core's draft response. If GitHub and Lark are disconnected, the response is in `needs_input` with a `sign_in` action, and the agent presents the sign-in links. After the user completes them, the agent asks Sagitta to verify the connections and resume the draft. Once the user has reviewed and registered the workflow, Sagitta runs it independently.

The skill path follows the same sequence, with the agent invoking the CLI directly. Both paths use the core's shared [task management operations](task-management.md#task-lifecycle).
