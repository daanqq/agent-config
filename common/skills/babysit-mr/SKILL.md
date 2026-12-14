---
name: babysit-mr
description: Monitor a GitLab merge request's pipeline and review activity, and handle CI flakes or review follow-ups.
disable-model-invocation: true
compatibility: Requires Python 3.10+ and glab authenticated for the MR host.
---

# Babysit MR

## Waiting

- **In T3 Code (default):** call `watch_pull_request` with the full GitLab MR URL and end your turn to wait for notifications. Stop watching before handback (`unwatch_pull_request`). Never write manual `sleep` or `until` polling loops.
- **Fallback (`mr-wait`):** use `mr-wait` (`~/.local/bin/mr-wait` or `scripts/mr-wait` in this skill) outside T3 Code, inside delegated subagents where `watch_pull_request` is unavailable, or when a downstream `created` job sits behind a `manual` gate (which `watch_pull_request` treats as `pending`; see `docs/agent/pipeline.md`).

```bash
mr-wait <mr-url> [--until pipeline|any-change] [--sha <commit>] [--timeout 90]
```

- Pass `--sha "$(git rev-parse HEAD)"` right after `git push` so it waits until GitLab updates the MR head.
- `pipeline` (default) treats `manual` as terminal (checks passed and stopped at a manual job such as `container_build`); report it immediately. `any-change` wakes on the first new event (reviews/comments).
- Exit codes: `0` = condition met or MR merged; `1` = action needed (failed/canceled pipeline, conflicts, timeout, unreachable); `2` = bad input or another live watcher already holds the MR (do not start a second one).
- Run `mr-wait` as a single background command and wait for its completion notification (never post "still waiting"). Restart it after each push or resolved exit 1.

## Pipeline, review, and target branch rules

- **Failed jobs:** inspect the job log (`glab ci trace <job-id>` or `glab api projects/<id>/jobs/<job-id>/trace`) before acting.
  - Caused by the diff: reproduce locally with the job's command, fix, verify, push, and resume watching.
  - Infrastructure flake (runner/network/registry/timeout with no code signal): retry once with `glab ci retry <job-id>`. A second identical failure is a blocker to report.
  - Already failing on the target branch: verify against the target's latest pipeline and report with the link instead of fixing unrelated code.
- **Manual jobs:** never start `container_build`, `deploy:*`, or retry beyond one flake without an explicit user instruction.
- **Review discussions:** handle unresolved threads via [`fix-gitlab-mr-review`](../fix-gitlab-mr-review/SKILL.md). Keep fixes scoped to real issues in the intended flow; decline low-ROI requests with a reason.
- **Target branch conflicts:** update only if the user asked to keep the MR current; use the repository's documented merge method (EChat: `git merge origin/<target>`, never rebase or force-push unless requested), recheck, push, and resume watching. Otherwise report the conflict.

Done when the current head pipeline reaches a terminal state (success or waiting only on manual jobs) and every observed event is resolved or reported with MR URL, head SHA, pipeline URL/status, and remaining manual jobs.
