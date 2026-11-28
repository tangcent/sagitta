# Sagitta implementation plan

Sagitta is in stage 1. The first milestone is a macOS CLI that turns a natural-language request into a reviewable workflow, saves an approved version, and runs it on schedule after the CLI exits. The runner measures model calls and token usage so we can verify the benefit of planning up front.

## Current status

The first implementation slice and the rest of stage 1 are in place:

- Workflow JSON format with typed operation inputs and outputs, references to earlier results, conditions, pinned operation versions and explicit model steps whose output is checked against a JSON Schema subset ([internal/workflow](../internal/workflow)).
- SQLite storage with migrations, a foreground service on a Unix socket in a private directory, and CLI commands to review, create, list, show, edit, pause, resume, delete, run now, cancel and inspect history.
- Cron triggers with a time zone, one catch-up run or a recorded skip for missed triggers, recorded overlap skips, and runs left unfinished by a stopped service marked interrupted without replay.
- `sagitta service install` writes and loads a per-user launch agent. Checked on macOS: after the CLI exited, the agent ran the first workflow on its cron schedule (one model call, then zero on the next run), and when its process was killed, launchd restarted it and the schedule continued.
- Model steps run through a provider interface. The only provider is a fake one, used by the tests and by `serve --model fake`. Tests verify the first workflow's zero-call, fixed-step and one-call paths, the schema retry and that failed runs leave task state unchanged.

Decisions made while implementing:

- Registering a hand-written workflow with `task create` approves it. A `task review` command shows the same review without storing anything.
- The approval covers the steps with their pinned operation versions. A change to the name, description or trigger keeps the approved version.
- Pausing and then resuming does not catch up on the triggers that fell due while paused.
- Deleting a task lets an active run finish on its version. The name becomes free for a new task.
- Go 1.26, because the pure-Go SQLite driver (`modernc.org/sqlite`) needs it. The driver avoids cgo.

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
