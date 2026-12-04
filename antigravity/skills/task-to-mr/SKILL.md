---
name: task-to-mr
description: Take a SpaceHub task from its URL to an open, reviewed GitLab merge request with a final pipeline status, unattended. Use when user mentions "task to mr"
argument-hint: "<SpaceHub task URL or T-ID> [constraints]"
---

# Task to MR

The user invoked this because they are not watching. Your updates go unread
until you stop, and a question waits hours for an answer. You own the task from
its URL to open merge requests whose pipelines reached a final status. Decide
what you can; ask only under "Asking".

Constraints in the arguments override the defaults below.

## Grant

The invocation is the user's explicit instruction to implement the task. It
replaces the ask-first step of the workflows below for:

- creating the task branch or worktree under `task-worktree`;
- commits, normal pushes to the task branch, and creating or updating its
  non-draft MR: `mr-echat` ships without its confirmation step;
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

## Steps

1. **Read the task.** Fetch it with
   [`fetch-spacehub-task`](../fetch-spacehub-task/SKILL.md) and analyze it under
   [`analyze-spacehub-task`](../analyze-spacehub-task/SKILL.md); its read-only
   default does not apply. Done when you can state the goal, the acceptance
   behavior, the affected repositories, and every open product question.
2. **Decide or ask.** Before starting implementation of the first MR, explicitly
   list every target repository (including affected Space services under
   `~/deploy/env/development/services/`) and agree on their scope upfront when
   proposing a plan or when including a repository is ambiguous (do not defer a
   Space service decision until after publishing EChat MRs). A question that
   changes the result (several reasonable behaviors, a contradiction the code
   cannot settle, a missing requirement) goes to the user under "Asking", all of
   them in one message. Settle the rest with the default closest to the task and
   current behavior, and record each as a decision.
3. **Branch.** If the task has no «Программирование» work, create it under
   `spacehub-write` («Programming work») so step 8 links the MR there. Fetch
   the base and follow
   [`task-worktree`](../task-worktree/SKILL.md): branch contract, hotfix base,
   isolation, and dependencies.
4. **Implement** the smallest change that reaches the goal, under the
   repository's coding standards and, for `.ts`/`.tsx`,
   [`typescript-best-practices`](../typescript-best-practices/SKILL.md). Fix the case the task describes, not every
   case that could exist. When the task's screenshot or text concerns only the
   mobile app, change only the mobile build and say in the report how desktop
   behaves. Verify third-party or platform semantics in pinned dependency source
   or docs before coding around them. For high-risk tasks (`>= 2` repositories
   sharing a new contract, Service Worker / persistent cache, or non-trivial
   async/lifecycle state), run one short read-only design review of a concise
   plan (~30 lines: contracts, invariants, races, dependency limits; single
   pass, no fix loop) via Codex (`gpt-6.2-sol`, `reasoningEffort: "high"`)
   before writing code. Check `~/.cache/review-gpt/quota-until` first (without
   a shell probe): if it is in the future, run that design review directly on
   `antigravity_antigravitywork` `gemini-4-neon` (`thought_level: "high"`). If
   the Codex design-review delegate fails with a quota stop (`usage limit`,
   `429 Too Many Requests`, or `exceeded retry limit`), first read its last
   output via `task_status` (including `Last assistant message`), cancel it
   with `task_cancel`, write the reset timestamp or `+1 hour` UTC
   (`YYYY-MM-DDTHH:MM:SSZ`) to `~/.cache/review-gpt/quota-until`, and if the
   design review is incomplete, run it on `gemini-4-neon` (`thought_level:
   "high"`) before writing code. When a single repository needs `> 5` substantive files
   or `>= 2` independent blocks, split the work into 2-4 verifiable vertical
   slices (each `<= 5` files, compiling and passing targeted tests on its own)
   and land them as local slice commits instead of accumulating one monolithic
   working tree.
5. **Prove**:
   - In every changed repository, run the commands its CI validate jobs run
     (read `.gitlab-ci.yml`) on the whole project, not only the changed files.
   - For a bug, reproduce the failure, then watch the same reproduction pass.
   - Run a brief **adversarial probe** inline (no separate report) for what the
     diff touches:
     - *Parsing, format, config, or optimization*: A/B test boundary/hostile
       inputs (`null`/`0`/`false`/`""`, escapes/UTF-8, malformed nested shapes)
       or run the literal CI/Helm/read-only artifact.
     - *Async state, cache, or lifecycle*: exercise late `await` across
       entity/generation switch, concurrent read-modify-write, and cold restart.
     - *New regression tests*: confirm each test fails if the guarded invariant
       is broken (do not mock away the owned boundary).
   - For UI, check the real page with `echat-browser-check`
     (`echat-adm-browser-check` for `tidy-adm`). Keep the task stand running
     afterwards: skip the wind-down of `echat-stand` step 5, so the user can
     open the stand from the report.
   - Add one focused test only when the behavior has none and the repository
     has a test setup.

   Done when every change in the diff has evidence observed in this session,
   and every check is green or its failure is shown on the base too.
6. **Review.** Run [`blast-radius`](../blast-radius/SKILL.md) over the whole
   change against the base when the diff touches shared state, protocols,
   lifecycle/async code, CI/deploy, external boundaries, `>= 2` repositories, or
   `> 5` substantive files, and fix what it proves broken (overlap it in
   parallel with slow checks like `test:coverage`, builds, or remote native
   compiles on a clean commit). For narrow local changes, skip `blast-radius`
   and record `Blast radius: skipped (local scope)`. Then follow
   [`review-auto`](../review-auto/SKILL.md) with `mode=auto` and `reviewer=auto`
   over the whole change, including any `blast-radius` fixes. For commit-sliced
   single-repo work (step 4), stage and commit each slice (`git add <paths> &&
   git commit`) and run a narrow `review-auto` pass (`scope: branch` over
   `HEAD~1..HEAD`, amending/fixing findings on that slice before moving to the
   next); run full-project step 5 checks once on the combined branch and limit
   the final pre-MR check to cross-slice integration and `blast-radius` instead
   of re-reviewing every slice from scratch. For multi-repo tasks, pipeline
   Round 1 on finished repositories while implementing the rest. Repeat the
   step 5 checks that cover each fix. Include a `Blast radius` section
   (findings, checks run, fixes, or `skipped (local scope)`) in both the
   Round 1 brief and the final report. If `delegate_task` or a required
   reviewer provider/model is missing, ask under "Asking".
7. **Publish** with [`mr-echat`](../mr-echat/SKILL.md). When changes are
   uncommitted, first stage exactly the task's files with `git add <paths>`, so
   its scope is `staged` and changes that existed before the task stay out of
   the commit; when work already lives in clean local slice commits on the task
   branch (and no unrelated dirty files remain), publish directly via
   `mr-echat`'s `scope: "commits"` without `git reset`. Its `notes.md` carries
   the intent, the step 2 decisions, the exact checks and results, and the
   review outcome. For several repositories use its batch and `link`.
8. **Link the task.** Add each missing MR URL to the `Merge requests` artifact
   following [`spacehub-write`](../spacehub-write/SKILL.md): it goes on the
   programming work, or on the task without one. Read that issue back to confirm.
9. **Pipeline.** In T3 Code, prefer `watch_pull_request` for every MR; fall back
   to [`babysit-mr`](../babysit-mr/SKILL.md) (`mr-wait --until pipeline`) only
   when `watch_pull_request` is unavailable. Fix failures the diff caused, prove the
   fix, push, and wait again. Done when each head pipeline is `success` or
   `manual`.
10. **Report.**

Stay active from step 3 to step 10. A final message before step 10 ends the
work, because nobody prompts you again. Wait for the reviewer and pipeline
updates through their completion notifications.

## Follow-up changes

When the user asks for more changes after the report, take them through steps
4-9. A follow-up that changes behavior gets a `review-auto` round under the
step 6 rules (and `blast-radius` when step 6's trigger applies), however small
it is and even when its effect is already measured.

## Screenshots on request

The MR and the task carry no screenshots unless the user asks. When asked,
follow [`references/screenshots.md`](references/screenshots.md).

## Asking

Ask only when you cannot continue alone:

- a product question from step 2;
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

Write in the user's language and lead with the outcome:

- MR links, head SHA, final pipeline status with its link;
- proof: checks with results, reproduction, browser checks;
- the task stand, after `echat-stand status <name>` shows it `running`: its
  `web=` and `mobile=` URLs from the latest `READY`, the refs it serves, and
  `echat-stand down <name>` to stop it;
- blast-radius: findings, executable checks run, and fixes (or confirmed none);
- review: rounds, models, fixed, declined, and disputed findings with both sides;
- the `Merge requests` artifact update;
- the decisions you made for the user;
- each problem found outside the task's scope: its cause, where it shows, the
  size of the fix, and your recommendation, so the user can decide in one
  answer;
- unverified risks;
- what remains for the user: `container_build`, deploys, colleague review,
  moving the programming work to review, and `needs user` findings.
