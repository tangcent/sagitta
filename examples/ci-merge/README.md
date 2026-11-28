# Merge a pull request when CI passes

This example polls one pull request every five minutes and merges it once every check run has passed on its current head commit. It reports each failing head commit once. It needs no model calls.

- `github.pr_status.json` is a reusable tool. It reads the pull request and the check runs for its head commit with GET requests only.
- `github.merge.json` is a reusable tool. It merges with the head commit's SHA. GitHub refuses that merge if the head moved after the checks were read, so a commit pushed in between is never merged without its own checks passing. The workflow reports the refusal, and the next run checks the new head.
- `workflow.json` uses both, plus `state.filter_unseen` and `state.mark_seen` to report a failure only once per commit.

Both tools declare the `github` connection, so their requests carry your GitHub credential and the code never sees it. Until you sign in, the draft waits with a `sign_in` action that links to the token page and gives the commands: store a fine-grained token with Pull requests and Checks read and Contents write access to the repository, then

```bash
security add-generic-password -s sagitta-github -a sagitta -w
sagitta connection set github --key-ref keychain:sagitta-github
```

and recheck the draft. The files contain placeholders: `__GITHUB_HOST__` (for example `api.github.com`), `__REPO__` (`owner/name`) and the pull request `number` (`0`). The tests run the example against a fake GitHub that requires the token (`internal/core/cimerge_test.go`, `internal/core/connections_test.go`).
