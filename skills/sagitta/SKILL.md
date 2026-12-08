---
name: sagitta
description: Create, change and inspect Sagitta tasks — local workflows that run on a schedule without an agent, such as "check my PRs every hour", "merge this PR when CI passes" or "summarize this file every morning". Use when the user asks for something to happen repeatedly or later, on a schedule, or wants to see or change a scheduled task or its runs.
---

# Sagitta

Sagitta plans a task once, here in your session, and then its background service runs the saved workflow on schedule with no agent involved. You drive it through the `sagitta` CLI. Always pass `--json` and read the response; do not parse the text output.

## The draft loop

1. Start a draft with the user's request in their own words:

   ```bash
   sagitta --json draft create --planner agent --request="<the request>"
   ```

   To change an existing task, add `--task=<task ID or name>`.

2. Every draft response has `draft_id`, `revision`, `state`, `summary` and `next_action`. Do what `next_action.type` says, then repeat with the new response:

   | `next_action.type` | What to do |
   | --- | --- |
   | `plan` | Read the brief with `sagitta --json draft brief <draft>`. Plan the workflow by following its `guide`, using only its catalog and sources. If the task needs something only an entry in the brief's `installable` list provides, ask for it with the brief's `require` command instead. Write the workflow (and any reusable tool documents) to files, then submit: `sagitta --json draft submit <draft> --revision N -f workflow.json --summary="<two or three plain sentences>" [--tool tool.json ...]`. A validation error explains what to fix; fix it and submit again. |
   | `choose` | Ask the user `next_action.message`, offering `next_action.options`. If `next_action.candidates` is set, these are things to install: send the choice with `sagitta --json draft decide <draft> --revision N --choose <name>` (or `--decline`). Otherwise send their reply: `sagitta --json draft answer <draft> --revision N --text="<their words>"`. |
   | `install` | The task needs a capability that is not installed. Tell the user what `next_action.install` is, why the task needs it, and the two ways to install it from `installs`: only for Sagitta (in Sagitta's data folder) or system-wide, each with its commands. Run the commands only if the user approves; then run `sagitta --json draft recheck <draft> --revision N`. If they decline, run `sagitta --json draft decide <draft> --revision N --decline`. |
   | `sign_in` | The workflow uses a connection, such as GitHub, that is not signed in. For each entry in `next_action.connections`, tell the user the reason, the `setup_url` where they create the credential, and the `setup` commands. The user runs those commands themselves: they store the credential, and Sagitta keeps only a reference to it. An entry for a command-line program such as `gh` has no credential to store: its setup commands install the program and run its own sign-in (`gh auth login`). When they say they are done, run `sagitta --json draft recheck <draft> --revision N`. |
   | `review` | Show the user the trigger, steps, effects, code and proposed tools. Ask whether to register it, then run `sagitta --json draft register <draft> --revision N` only after they explicitly approve. You may offer `sagitta --json draft test <draft> --revision N` first. If Sagitta reports `write_confirmation_required`, show the effects and get explicit approval for the test itself before using `--allow-writes` with the reviewed revision. Those effects can really occur. |
   | `none` | Nothing is left to do. |

   `next_action.call` shows the command that answers the action.

3. Always pass the `revision` from the latest response. If the draft changed elsewhere, the command fails with `stale_revision` and `error.current` holds the draft as it is now: show the user what changed and continue from that revision. Never retry with an old revision.

4. Before testing or registering, tell the user about each `provider_guidance` message in the draft response. If an entry includes `codex_path`, ask whether to switch Sagitta's default runtime to that signed-in Codex CLI. Only after explicit approval, save that unchanged entry as JSON and run `sagitta --json provider use-codex <offer.json>`. Read the draft again afterward. A model step that names a provider explicitly keeps using it. If a model run or draft test fails, show the error and use `sagitta --json provider check [name]` for current setup guidance. Ask the user to fix the sign-in or explicitly approve a different provider before retrying.

## Rules

- Never ask the user for a credential, put one in a command, workflow, file or message, or read one from the keychain or environment. Credentials stay with the user; Sagitta stores where they live (`env:NAME` or `keychain:SERVICE`). If the user stored one and asks you to connect it, run `sagitta --json connection set <name> --key-ref=<reference>`.
- Registering approves the workflow to run unattended with the permissions the review shows. Never register without the user's approval in this conversation.
- Plan for runs that do nothing to be cheap: follow the guide's rules on conditions and state.
- If the service is not running (`the Sagitta service is not running`), check it with `sagitta service status` and tell the user to register it with `sagitta service install`.

## Other commands

- `sagitta --json task list`, `task show <task>`, `task pause|resume <task>`, `task run <task> --wait`.
- `sagitta --json run list [--task=<task>]`, `run show <run>`, `run cancel <run>`.
- `sagitta --json connection list`, `connection check <name>`.
- `sagitta --json cli list`, `cli check <name>`: the command-line programs workflows can run, as the service sees them.
- `sagitta --json skill list [--available]`, `skill show <name>[@version] [--file <path>]`: the skills stored for planning, and the skills installed for agents that could be stored. Storing one (`sagitta skill add <folder>`) copies the user's skill into Sagitta, so ask the user before you run it.
- `sagitta --json draft list`, `draft show <draft>`.

The Sagitta MCP server (`sagitta mcp`) offers the same operations as tools and returns the same responses.
