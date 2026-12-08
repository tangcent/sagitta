package mcp

// Instructions is sent to the client at initialization.
const Instructions = `Sagitta plans a task once and then runs it on a schedule without an agent. Work through a draft:
1. draft_create with the user's request. Every draft response has draft_id, revision, state and next_action.
2. Follow next_action.type:
   - plan: call draft_brief and follow its guide. If the workflow needs an entry from the brief's installable list, call draft_require with its name and why it is needed. Otherwise plan the workflow and call draft_submit.
   - choose with candidates: ask which dependency to install, then call draft_decide with choose (or decline).
   - choose without candidates: ask the user next_action.message (with next_action.options) and send the reply with draft_answer.
   - install: tell the user what next_action.install is, why the task needs it, and the two places it can go (installs: only for Sagitta, or system-wide) with their commands. Run the commands only if the user approves; then call draft_recheck. If they decline, call draft_decide with decline.
   - sign_in: tell the user which connections to sign in to, using next_action.connections (reason, setup_url and the setup commands they run themselves). Never ask for or handle the credential. When they say they are done, call draft_recheck.
   - review: show the user the review (trigger, steps, effects, code) and ask for approval. Call draft_register only after they approve. Before a draft_test that can write outside Sagitta, show the effects and obtain explicit approval for that test, then pass allow_writes and the reviewed revision.
   - none: nothing to do.
3. Always pass the revision from the latest response. A stale_revision error carries the current draft in error.current; show it to the user and continue from it.
4. If a draft reports provider_guidance, show the issue in its message to the user before testing or registering it. If codex_path is present, ask whether to use the signed-in Codex CLI as Sagitta's default runtime for model steps. Only after explicit approval, pass that unchanged guidance object to provider_use_codex. Then check the draft again. A provider named explicitly in a workflow is never switched by this action. If a model run or test failed, report its error and use provider_check to get current setup guidance.
5. Use draft_list to find an earlier draft and draft_show to continue it. For registered tasks, use task_show for the approved workflow. If the user asks to run an approved task now, call task_run. Use the returned run ID (or find it with run_list) and call run_show for step results and model usage. Pause or resume an approved task with task_pause and task_resume, and cancel a running run with run_cancel.`

type param struct {
	Name, Type, Description string
	Required                bool
	Enum                    []string
}

type tool struct {
	Name, Title, Description string
	Params                   []param
	ReadOnly                 bool
	OpenWorld                bool
	Destructive              bool
	Build                    func(a *argReader) []string
}

func (t *tool) schema() map[string]any {
	props := map[string]any{}
	req := []string{}
	for _, p := range t.Params {
		s := map[string]any{"type": p.Type, "description": p.Description}
		if len(p.Enum) > 0 {
			s["enum"] = p.Enum
		}
		if p.Type == "array" {
			s["items"] = map[string]any{"type": "object"}
		}
		props[p.Name] = s
		if p.Required {
			req = append(req, p.Name)
		}
	}
	return map[string]any{"type": "object", "properties": props, "required": req, "additionalProperties": false}
}

func (t *tool) annotations() map[string]any {
	return map[string]any{"title": t.Title, "readOnlyHint": t.ReadOnly, "destructiveHint": t.Destructive, "openWorldHint": t.OpenWorld}
}

func lookup(name string) *tool {
	for i := range tools {
		if tools[i].Name == name {
			return &tools[i]
		}
	}
	return nil
}

var (
	pDraft    = param{Name: "draft_id", Type: "string", Description: "the draft's ID", Required: true}
	pRevision = param{Name: "revision", Type: "integer", Description: "the revision from the latest draft response", Required: true}
	pTask     = param{Name: "task", Type: "string", Description: "registered task ID or name", Required: true}
)

var tools = []tool{
	{Name: "provider_check", Title: "Check model provider setup", ReadOnly: true,
		Description: "Check the default runtime or a named provider. Relay any guidance message to the user. If codex_path is returned, ask whether to use its existing login for default model steps.",
		Params:      []param{{Name: "provider", Type: "string", Description: "explicit provider name, or omit it to check the default runtime"}},
		Build: func(a *argReader) []string {
			args := []string{"provider", "check"}
			if name := a.str("provider", false); name != "" {
				args = append(args, a.id("provider"))
			}
			return args
		}},
	{Name: "provider_use_codex", Title: "Use the signed-in Codex CLI",
		Description: "Set the signed-in Codex CLI as the default runtime. Only call after the user explicitly approves changing that default. Pass the unchanged guidance object returned by Sagitta.",
		Params:      []param{{Name: "offer", Type: "object", Description: "the unchanged provider guidance object containing codex_path and revision", Required: true}},
		Build: func(a *argReader) []string {
			return []string{"provider", "use-codex", a.file("offer", a.object("offer", true))}
		}},
	{Name: "draft_create", Title: "Start a task draft",
		Description: "Start a draft from the user's request in plain words, or a change to an existing task. Returns the draft response; follow its next_action.",
		Params: []param{{Name: "request", Type: "string", Description: "what the task should do, in the user's words", Required: true},
			{Name: "task", Type: "string", Description: "edit this existing task (ID or name)"},
			{Name: "planner", Type: "string", Description: "who plans: agent (you, in this session) or service (Sagitta's configured planner). Default: service if one is configured.", Enum: []string{"agent", "service"}}},
		Build: func(a *argReader) []string {
			args := []string{"draft", "create", "--request=" + a.str("request", true)}
			if t := a.str("task", false); t != "" {
				args = append(args, "--task="+t)
			}
			if p := a.str("planner", false); p != "" {
				args = append(args, "--planner="+p)
			}
			return args
		}},
	{Name: "draft_show", Title: "Show a draft", ReadOnly: true,
		Description: "Return a draft's current response, including its review once a workflow is planned.",
		Params:      []param{pDraft},
		Build:       func(a *argReader) []string { return []string{"draft", "show", a.id("draft_id")} }},
	{Name: "draft_list", Title: "List drafts", ReadOnly: true,
		Description: "List drafts with their state and latest revision, so an earlier or interrupted draft can be found and continued with draft_show.",
		Build:       func(a *argReader) []string { return []string{"draft", "list"} }},
	{Name: "draft_brief", Title: "Read the planning brief", ReadOnly: true,
		Description: "For next_action plan: read the guide, catalog, sources and conversation. If the workflow needs an entry from installable, call draft_require with its name and why it is needed.",
		Params:      []param{pDraft},
		Build:       func(a *argReader) []string { return []string{"draft", "brief", a.id("draft_id")} }},
	{Name: "draft_submit", Title: "Submit a planned workflow",
		Description: "Submit the workflow you planned from the brief, with any reusable tools it proposes. Sagitta validates it and returns the draft for review, or a sign_in action if a connection it uses is not signed in.",
		Params: []param{pDraft, pRevision,
			{Name: "workflow", Type: "object", Description: "the workflow document, as described in the brief's guide", Required: true},
			{Name: "summary", Type: "string", Description: "two or three plain sentences for the person approving the task", Required: true},
			{Name: "tools", Type: "array", Description: "reusable tool documents proposed with the workflow"}},
		Build: func(a *argReader) []string {
			args := []string{"draft", "submit", a.id("draft_id"), "--revision", a.revision(),
				"-f", a.file("workflow", a.object("workflow", true)), "--summary=" + a.str("summary", true)}
			if ts, ok := a.args["tools"]; ok && ts != nil {
				list, ok := ts.([]any)
				if !ok {
					a.fail("tools must be an array of tool documents")
				}
				for _, t := range list {
					if _, ok := t.(map[string]any); !ok {
						a.fail("each tool must be a JSON object")
					}
					args = append(args, "--tool", a.file("tool", t))
				}
			}
			return args
		}},
	{Name: "draft_answer", Title: "Answer the draft's question",
		Description: "Send the user's answer to a choose action, or a change they asked for. Use the user's own words.",
		Params:      []param{pDraft, pRevision, {Name: "text", Type: "string", Description: "the user's answer or requested change", Required: true}},
		Build: func(a *argReader) []string {
			return []string{"draft", "answer", a.id("draft_id"), "--revision", a.revision(), "--text=" + a.str("text", true)}
		}},
	{Name: "draft_require", Title: "Ask for a missing capability",
		Description: "While planning, ask for a capability the catalog lacks, using a name or capability word from the brief's installable list and the reason the task needs it. The draft then waits with an install or choose action for the user.",
		Params: []param{pDraft, pRevision,
			{Name: "capability", Type: "string", Description: "an installable entry's name or one of its capability words", Required: true},
			{Name: "reason", Type: "string", Description: "why the task needs it, in a few words for the user", Required: true}},
		Build: func(a *argReader) []string {
			return []string{"draft", "require", a.id("draft_id"), "--revision", a.revision(), "--capability=" + a.str("capability", true), "--reason=" + a.str("reason", true)}
		}},
	{Name: "draft_decide", Title: "Choose or decline an installation",
		Description: "Send the user's decision on a choose action between installable candidates (choose), or decline an install or choose action so the task is planned without it (decline: true).",
		Params: []param{pDraft, pRevision,
			{Name: "choose", Type: "string", Description: "the candidate the user chose"},
			{Name: "decline", Type: "boolean", Description: "true when the user declines installing anything"}},
		Build: func(a *argReader) []string {
			args := []string{"draft", "decide", a.id("draft_id"), "--revision", a.revision()}
			if d, _ := a.args["decline"].(bool); d {
				return append(args, "--decline")
			}
			return append(args, "--choose", a.id("choose"))
		}},
	{Name: "draft_recheck", Title: "Recheck sign-ins or an installation",
		Description: "After the user says they completed a sign_in or install action, check again. A signed-in draft returns to review; an installed capability is registered and the draft returns to plan. If nothing changed, the revision stays the same.",
		Params:      []param{pDraft, pRevision},
		Build: func(a *argReader) []string {
			return []string{"draft", "recheck", a.id("draft_id"), "--revision", a.revision()}
		}},
	{Name: "draft_test", Title: "Test-run a draft",
		Description: "Run the draft once from empty state without registering it. A workflow that can write outside Sagitta needs separate, explicit user approval for the test. After approval, pass allow_writes and the reviewed revision.",
		Params: []param{pDraft,
			{Name: "revision", Type: "integer", Description: "the reviewed draft revision, required when allow_writes is true"},
			{Name: "allow_writes", Type: "boolean", Description: "allow real external writes for this one test after the user explicitly approves"}},
		Build: func(a *argReader) []string {
			args := []string{"draft", "test", a.id("draft_id")}
			if _, ok := a.args["revision"]; ok {
				args = append(args, "--revision", a.revision())
			}
			if allow, _ := a.args["allow_writes"].(bool); allow {
				args = append(args, "--allow-writes")
			}
			return args
		}},
	{Name: "draft_register", Title: "Approve and register",
		Description: "Approve the reviewed workflow and schedule it. Call this only after showing the user the review and getting their explicit approval: registering lets it run unattended with the permissions shown.",
		Params:      []param{pDraft, pRevision},
		Build: func(a *argReader) []string {
			return []string{"draft", "register", a.id("draft_id"), "--revision", a.revision()}
		}},
	{Name: "connection_list", Title: "List connections", ReadOnly: true,
		Description: "List the integrations Sagitta can sign in to and where each signed-in connection's credential is stored (a reference, never the credential).",
		Build:       func(a *argReader) []string { return []string{"connection", "list"} }},
	{Name: "connection_check", Title: "Check a connection", ReadOnly: true,
		Description: "Check whether a connection is signed in.",
		Params:      []param{{Name: "name", Type: "string", Description: "integration name, such as github", Required: true}},
		Build:       func(a *argReader) []string { return []string{"connection", "check", a.id("name")} }},
	{Name: "connection_set", Title: "Connect a stored credential",
		Description: "Point a connection at a credential the user has already stored, by reference: env:NAME or keychain:SERVICE. Never pass the credential itself.",
		Params: []param{{Name: "name", Type: "string", Description: "integration name, such as github", Required: true},
			{Name: "key_ref", Type: "string", Description: "env:NAME or keychain:SERVICE", Required: true},
			{Name: "host", Type: "string", Description: "the integration's API host, if not the default"}},
		Build: func(a *argReader) []string {
			args := []string{"connection", "set", a.id("name"), "--key-ref=" + a.str("key_ref", true)}
			if h := a.str("host", false); h != "" {
				args = append(args, "--host="+h)
			}
			return args
		}},
	{Name: "task_list", Title: "List tasks", ReadOnly: true,
		Description: "List registered tasks with their schedule and next run.",
		Build:       func(a *argReader) []string { return []string{"task", "list"} }},
	{Name: "task_show", Title: "Show a task", ReadOnly: true,
		Description: "Show the registered task, its current approved workflow, version, and trigger.",
		Params:      []param{pTask},
		Build:       func(a *argReader) []string { return []string{"task", "show", "--", a.str("task", true)} }},
	{Name: "task_run", Title: "Run an approved task now", OpenWorld: true, Destructive: true,
		Description: "Start the task's current approved workflow now, including any external effects it defines. Call only if the user asks to run it. Returns a run ID for run_show.",
		Params:      []param{pTask},
		Build:       func(a *argReader) []string { return []string{"task", "run", "--", a.str("task", true)} }},
	{Name: "task_pause", Title: "Pause a task",
		Description: "Pause a registered task so its trigger stops. The approved workflow, state and history are kept. Call task_resume to enable it again.",
		Params:      []param{pTask},
		Build:       func(a *argReader) []string { return []string{"task", "pause", "--", a.str("task", true)} }},
	{Name: "task_resume", Title: "Resume a task",
		Description: "Resume a paused task and return it to its schedule.",
		Params:      []param{pTask},
		Build:       func(a *argReader) []string { return []string{"task", "resume", "--", a.str("task", true)} }},
	{Name: "run_list", Title: "List runs", ReadOnly: true,
		Description: "List recent runs, optionally for one task.",
		Params:      []param{{Name: "task", Type: "string", Description: "task ID or name"}},
		Build: func(a *argReader) []string {
			args := []string{"run", "list"}
			if t := a.str("task", false); t != "" {
				args = append(args, "--task="+t)
			}
			return args
		}},
	{Name: "run_show", Title: "Show run details", ReadOnly: true,
		Description: "Inspect a run by ID, including its status, step results and model usage when available.",
		Params:      []param{{Name: "run_id", Type: "string", Description: "run ID from task_run or run_list", Required: true}},
		Build:       func(a *argReader) []string { return []string{"run", "show", a.id("run_id")} }},
	{Name: "run_cancel", Title: "Cancel a run", Destructive: true,
		Description: "Request cancellation of a run. No later step starts, but a step already writing may finish; call run_show afterwards to see what happened.",
		Params:      []param{{Name: "run_id", Type: "string", Description: "run ID from task_run or run_list", Required: true}},
		Build:       func(a *argReader) []string { return []string{"run", "cancel", a.id("run_id")} }},
}
