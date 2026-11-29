---
name: "git-commit"
description: "Writes branch names, commit messages and PR titles in this repo's format. Invoke when creating a branch, writing or rewording a commit, opening or retitling a PR, or folding follow-up changes into an existing commit."
---

# Git conventions

`.github/workflows/auto-label.yml` checks the **branch name**, the **PR title**
and the **first line of every commit** in a PR. It applies a `type:*` label and
posts one comment listing whatever does not match.

## Branch names

```
<type>/<slug>
```

- `<type>` is one of the commit types below. Branch names also accept `feature`
  as an alias for `feat`.
- `<slug>` is lowercase kebab-case, 2–5 words, describing the change. No dates,
  no issue numbers alone, no `wip`.
- Always branch from `main`. One branch per PR; delete it after merge.

```text
feat/task-scheduler
fix/cron-missed-trigger
docs/workflow-format
chore/auto-label-ci
release/v1.2.3
```

Do not put a person, tool, agent or editor in a prefix (`joe/`, `tmp/`,
`wip/`). A branch is named after what changes, not who or what changed it.

## Commit subjects

```
<type>(<scope>)!: <subject>
```

`type` is required, `scope` is optional, `!` marks a breaking change.

| Type | Use for | Label |
| :--- | :--- | :--- |
| `feat` | Something new a user can do | `type: new feature` |
| `fix` | Something that was broken for a user | `type: bug` |
| `refactor` | Restructuring with no behavior change | `type: enhancement` |
| `enhance` | Improvement to an existing feature | `type: enhancement` |
| `perf` | Faster or cheaper, same behavior | `type: enhancement` |
| `docs` | Documentation only | `type: doc` |
| `test` | Tests only | `type: test` |
| `build` | Go module, dependencies, packaging | `type: chore` |
| `chore` | Tooling, CI, scripts, repo maintenance | `type: chore` |
| `style` | Formatting only | `type: chore` |
| `amend` | Small correction to a recent change | `type: amend` |
| `release` | Reserved for `release vX.Y.Z` | `release` |

- There is no `ci` type — CI changes are `chore(ci): …`.
- **Scopes** are the area a user would recognize: `cli`, `core`, `workflow`,
  `store`, `service`, `runner`, `cron`, `launchd`, `ops`, `schema`, `model`,
  `client`, `docs`, `ci`. Check `git log --oneline` for the scope used for that
  area before inventing a new one.

## Subject rules

- Lowercase, imperative, no trailing period: `fix(cron): record a skipped run
  for a missed trigger`. Not `Fixed …`, not `Fixes …`.
- Aim for ≤ 50 characters; never over 72. GitHub appends ` (#1234)` on
  squash-merge, so leave room for it.
- Describe what the user observes or can now do, not the mechanism. Internal
  words (store, registry, refactor of X into Y) belong in the body.
- Name the symptom a `fix` removes and the capability a `feat` adds.
- No emojis. No tool or agent names, and no tool/agent co-author trailers — a
  commit records the change, not the assistant that typed it.
- `fixup!`, `squash!` and `Merge branch …` subjects fail the check; squash them
  before pushing.

## Bodies

- One blank line after the subject; wrap at 72 columns.
- Required for `feat`, `fix`, `refactor` and `perf`. A one-line `docs`,
  `chore`, `test` or `build` commit may skip it.
- **`fix`** — problem (what the user saw), root cause (name the file, type or
  method), solution (what changed and why that fixes the cause), impact (what
  else the path touches, what is deliberately unchanged).
- **`feat` / `enhance`** — what the user can now do and how to reach it, then
  the notable implementation choices and their limits.
- **`refactor` / `perf`** — why, and evidence that behavior is unchanged (tests
  run, measurements).

## Issue footer

At the very bottom, after a blank line:

- `Fixes #123` — the commit fully resolves the issue.
- `Refs #123` — related or partial.

## One commit per branch

A branch / PR holds **exactly one commit**. Review fixes, missed files and
test tweaks are folded into it:

```bash
git commit --amend --no-edit                       # fold staged changes
git commit --fixup=<sha> && git rebase -i --autosquash origin/main
git push --force-with-lease                        # own PR branch only
```

Keep the message unless the fix changes what the commit does; then update the
body, and the subject if the user-visible effect changed.

Several commits are allowed only when each one is deliberately self-contained
and meant to be reviewed on its own: a large mechanical rename kept apart from
the behavior change, a planned series of independent steps, or a revert.

## PR titles

A PR title follows exactly the same subject rules — squash-merge turns it into
the subject on `main`. Update the title when the PR's purpose changes.

## Example

```text
fix(cron): record a skipped run for a missed trigger

A task whose cron time passed while the service was stopped ran late
or not at all, and the run history showed nothing about the miss.

Root cause: `scheduler.tick` only looked at the next due time, so a
trigger that fell due between shutdown and startup was invisible once
the next tick moved the cursor forward.

Solution: compare the last seen trigger time with now on startup and,
per the workflow's missed-trigger policy, either run once or record a
skipped run. The cursor advances only after the decision is stored.

Impact: startup and wake-from-sleep only. The normal tick path and the
overlap policy are unchanged.

Fixes #42
```
