# Sagitta

Sagitta is a local-first automation project for turning natural-language requests into inspectable workflows. An LLM helps work out the steps when you create or change a task. A background service then runs the saved workflow when its trigger fires.

**Status** — Early implementation. The runtime, task management and scheduler from stage 1 of the [implementation plan](docs/implementation-plan.md) work from the CLI with hand-written workflows. Natural-language planning, generated code, integrations and the other entry points described below are still design.

## Install

Every install starts from the same base: the Sagitta CLI and its background service. The web dashboard, the agent skill, and the MCP server are optional components that the CLI adds on top.

| Method | How |
| --- | --- |
| Desktop app | Download and run the installer. It includes the CLI and background service, and its settings can add the other components. |
| CLI | Run the install script below. |
| Agent skill | Install the CLI, then run `sagitta install skills`. |
| MCP server | Install the CLI, then run `sagitta install mcp`. |

The install script's final URL is not yet decided:

```sh
curl -fsSL <install-script-url> | sh
```

The script installs the CLI and registers the background service. It then asks which optional components to add. Anything you skip can be added later:

```sh
sagitta install web
```

```sh
sagitta install skills
```

```sh
sagitta install mcp
```

An agent installing Sagitta for you can't answer the prompts, so it names the components up front:

```sh
curl -fsSL <install-script-url> | sh -s -- --with skills,mcp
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
| Desktop app | The app calls Sagitta Core. |
| Web dashboard | After `sagitta install web`, the background service serves a local dashboard with the same operations as the other clients. Bookmark it, or reopen it with `sagitta web open`. |
| CLI | The CLI calls Sagitta Core and can be used without the desktop app. |
| Agent skill | An agent follows the Sagitta skill and calls the CLI. |
| MCP server | An agent calls a Sagitta MCP tool, which invokes the CLI. |

Agents such as Claude and Codex can use either integration to relay requests for user input. For example, an agent can ask whether to install an integration, guide you through GitHub or Lark sign-in, and resume the same task draft afterward.

## Tasks and tools

- List and inspect tasks, create and edit them, pause or resume their schedules, and delete task definitions. Stop an active run separately.
- Browse past executions and inspect their outcomes, step logs, and model usage.
- Browse installed skills and tools, as well as reusable tools that Sagitta has generated and you have approved while planning tasks.

## Development

Requires Go 1.26. The service stores everything in one directory (default `~/Library/Application Support/Sagitta`, or `$SAGITTA_HOME`, or `--home`).

```sh
go build -o sagitta ./cmd/sagitta
```

Start the service in the foreground. `--model fake` enables a deterministic stand-in model provider so model steps can run; without it, model steps fail with "no model provider is configured".

```sh
./sagitta serve --model fake
```

In another terminal, register and run the first workflow. Its fixture path must be absolute:

```sh
sed "s#__FIXTURE__#$PWD/examples/review-requests/fixture.json#" examples/review-requests/workflow.json > /tmp/review-requests.json
./sagitta task review -f /tmp/review-requests.json
./sagitta task create -f /tmp/review-requests.json
./sagitta task run review-requests --wait
./sagitta run list
```

The first run logs the explicit review request and makes one model call for the ambiguous comment. Running it again makes zero model calls, because the task remembers what it handled. Other commands: `task list|show|edit|pause|resume|delete`, `run show|cancel`, `ops list`, and `--json` on any of them. `sagitta help` lists them all.

To keep the service running after the terminal closes, install it as a per-user launch agent (macOS):

```sh
./sagitta service install --model fake
./sagitta service status
./sagitta service uninstall
```

`sagitta service plist` prints the launch agent definition without installing it.

Run the tests with `go test ./...`. The workflow format is described in [internal/workflow/workflow.go](internal/workflow/workflow.go), and [examples/review-requests](examples/review-requests) holds the first workflow.

## Documentation

- [Branch and commit conventions](.skills/git-commit/SKILL.md)
- [Architecture](docs/architecture.md)
- [Task creation and user interaction](docs/task-creation.md)
- [Task management and tool catalog](docs/task-management.md)
