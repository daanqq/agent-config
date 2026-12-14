---
name: task-to-mr
description: Take a SpaceHub task from URL to an open, reviewed GitLab MR with a final pipeline, or apply follow-up changes to an existing branch/MR unattended. Use when user mentions "task to mr".
argument-hint: "<SpaceHub task URL, T-ID, or MR URL> [constraints]"
---

# Task to MR

Own the requested change through verification, independent review, publication
and final pipeline status. Choose how to get there within the grant below.
For a follow-up reuse the existing task, branch and MR.

Constraints in the arguments override the defaults below.

## Grant

The invocation is the user's explicit instruction to implement the task. It
replaces the ask-first step of the workflows below for:

- creating the task branch or worktree under `task-worktree`;
- commits, normal pushes to the task branch, and creating or updating its
  non-draft MR via `mr-echat`;
- the local stand: starting it, browser checks, and writes to local databases
  through `echat-browser-check` / `echat-adm-browser-check` with the `local`
  profile, and local migrations through `echat-migrations`;
- retrying one flaky CI job under `babysit-mr`;
- creating the task's «Программирование» work when it has none;
- adding MR links to the `Merge requests` artifact in SpaceHub.

Outside the grant: merge, `container_build`, `deploy:*`, any force push,
queries, migrations, or API checks against non-local databases, other SpaceHub
writes (statuses, time, comments, other artifacts), replies or reactions in MR
discussions, repositories the task does not need, checks with external side
effects (real invitations, emails, messages to customers), and RIES
functionality. Project instructions still apply; the grant removes only the
ask-first step.

## Intent and scope

Read the task with [fetch-spacehub-task](../fetch-spacehub-task/SKILL.md) and
[analyze-spacehub-task](../analyze-spacehub-task/SKILL.md). The implementation
grant above applies. Identify the observable outcome, constraints and all affected
repositories, including Space services, before editing. Resolve routine choices
from the task and existing behavior. Ask together about product forks or
ambiguous scope before committing to a solution.

## Workspace

Use [spacehub-write](../spacehub-write/SKILL.md) for missing «Программирование»
work. Reuse an existing task branch or MR and check its remote state without
discarding local changes. Otherwise follow [task-worktree](../task-worktree/SKILL.md)
for the base, branch, isolation and dependencies.

## Implementation and evidence

Choose the order of work and commit boundaries. Keep the change scoped to the
agreed behavior and platforms. Follow each repository's standards.

- For bugs, reproduce the failure and verify the same scenario after the fix.
  If reproduction is blocked, explain the gap and test the nearest reliable boundary.
- Run required validation for each affected repository, including applicable
  CI checks. Reuse current results and rerun checks affected by later edits.
  For shared state, async work or protocols, test the actual failure boundary.
- For UI, verify in the running app with `echat-browser-check` or
  `echat-adm-browser-check`. Keep the task stand running for handoff.
- Before publication, account for every changed artifact and any failed check.
  Verify suspected pre-existing failures on the base.

## Independent review

Obvious localized fixes (one repository, layout/CSS/assets/text or a small bug
with no shared state, protocols, migrations, or cross-service contracts) may
skip external review when local checks and UI verification confirm the behavior.

For changes touching business logic, async state, shared state, contracts, CI,
or multiple services, use [review-auto](../review-auto/SKILL.md) in `mode=auto`
for one integrated review of the complete change (for complex or high-risk
changes, `review-auto` uses Carbon with an integrated blast-radius pass). Follow
its reviewer selection, complexity budget and two-round cap. Resolve or
explicitly decline (`wontfix` with rationale) every review finding before
publication. Include the outcome in MR notes.

## Delivery

Use [mr-echat](../mr-echat/SKILL.md) with the explicit service path for each
EChat MR. Stage only task paths after checking the index. Do not mix in unrelated
changes. For a clean branch with local commits use the helper's commits scope
without resetting. Supply intent, decisions, checks, review evidence and any
limitations in the notes. For several services use batch preparation and mutual
links. In T3 link each published or updated MR immediately by full URL.

Add only missing MR URLs to the SpaceHub `Merge requests` artifact on the
programming work, or the task if no work exists. Read it back to verify.

Verify each current head pipeline. Success or a pipeline waiting only on manual
jobs is terminal. Do not start manual jobs. Fix failures caused by the change,
verify and push again. For a pending pipeline in T3, use `watch_pull_request`
with the full GitLab URL and yield as instructed. Resume on notification and
verify the head again. Stop watching before handoff. Outside T3 or when the
watch tool is unavailable, use [babysit-mr](../babysit-mr/SKILL.md).
Check GitLab's actual job dependencies before waiting on a downstream
`created` job behind a manual gate.

## Follow-up changes

Reuse the existing branch, MR and task links. Confirm only missing context,
verify the delta and update the MR description and pipeline. For a new behavior
change, review that delta. Text-only and mechanical follow-ups need no new
review. Fixes within an ongoing review share its original budget.

## Screenshots on request

The MR and the task carry no screenshots unless the user asks. When asked,
follow [`references/screenshots.md`](references/screenshots.md).

## Asking

Ask only when you cannot continue alone:

- an unresolved product or scope question;
- the change cannot be proven without an action outside the grant;
- a failure outside the diff blocks a check or the pipeline;
- the next step is outside the grant;
- the task is already solved, obsolete, or needs decomposition into several
  task branches.

Finish everything that does not depend on the answer first. Then ask once with
the full context: task link, MR links, what blocks you, and the options with
your recommendation first. Use the harness's question tool when it has one;
otherwise end the turn with the question as the first line of the final
message.

## Report

Lead with the outcome in the user's language. Include MR links, head SHAs,
pipeline links and status, SpaceHub links, proof of behavior, review decisions,
assumptions, unverified risks and remaining manual actions. For a running stand,
verify its status and include the latest web/mobile URLs, served refs and stop
command. Include the review telemetry line once.
