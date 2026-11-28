# Merge a pull request when CI passes

This example polls one pull request every five minutes and merges it once every check run has passed on its current head commit. It reports each failing head commit once. It needs no model calls.

- `github.pr_status.json` is a reusable tool. It reads the pull request and the check runs for its head commit with GET requests only.
- `github.merge.json` is a reusable tool. It merges with the head commit's SHA. GitHub refuses that merge if the head moved after the checks were read, so a commit pushed in between is never merged without its own checks passing. The workflow reports the refusal, and the next run checks the new head.
- `workflow.json` uses both, plus `state.filter_unseen` and `state.mark_seen` to report a failure only once per commit.

The files contain placeholders: `__GITHUB_HOST__` (for example `api.github.com`), `__REPO__` (`owner/name`) and the pull request `number` (`0`). Requests are not authenticated yet. Credentials for integrations such as GitHub come with stage 4, so today the example runs against a fake GitHub in the tests (`internal/core/cimerge_test.go`).
