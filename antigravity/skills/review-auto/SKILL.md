---
name: review-auto
description: Independent multi-model code review (Codex GPT and/or Gemini 4 Carbon) with triage and optional auto-fix loop. Use when the user asks for an independent, GPT, Codex, or Carbon review, or when task-to-mr reaches its review step. A plain request to review code is code-review, not this skill.
argument-hint: "[reviewer=auto|gpt|carbon|both] [model=gpt-6.2-sol] [thinking=high] [mode=auto] [extra focus]"
---

Run a read-only independent review through Codex GPT and/or Gemini 4 Carbon via T3 Code `delegate_task`, then triage its findings. By default the output is a proposal for the user: never apply fixes from the review yourself. `mode=auto`, used by [`task-to-mr`](../task-to-mr/SKILL.md), replaces the stop after triage with the fix loop in section 5.

## 1. Parse arguments

- `reviewer=<target>`: default `auto`. One of `auto`, `gpt`, `carbon`, `both`:
  - `gpt`: Codex `gpt-6.2-sol` (or `model=<id>`). Fast, surgical adversarial probes; default for narrow changes and all Round 2+ delta verification.
  - `carbon`: Antigravity `gemini-4-carbon`. Deep, broad-context audit across architecture, spec coverage, security, and repository standards.
  - `both`: run `gpt` and `carbon` in **parallel in Round 1**, merge both sets into one fix pass, and run Round 2+ delta verification on `gpt` alone (include `carbon` in Round 2+ only while an open blocker found specifically by Carbon needs broad-context verification).
  - `auto`: choose `gpt` for narrow local changes (1 repository, <= 5 substantive files, no high-risk zone), and `both` when any complexity trigger holds: `>= 2` repositories, large diff / new subsystem (`> 5` substantive files), or a high-risk zone (async/lifecycle/state, cache/SW/persistence, protocol/contract, CI/build/deploy, auth/security, perf refactoring).
- `model=<id>`: default `gpt-6.2-sol` (for the Codex `gpt` reviewer). Check unknown ids with `orchestrator_capabilities` (`search`).
- `thinking=<level>`: default `high`. Maps to Codex `reasoningEffort` (`low|medium|high|xhigh|max|ultra`; pass explicitly because the Codex default is `low`) and Antigravity `thought_level`.
- `mode=auto`: run the fix loop in section 5.
- Any remaining text is an extra review focus.

## 2. Write the brief

The reviewer must load the `code-review` skill, which defines the review process and report format. Start the brief according to the target provider:

- **Codex (`gpt`)**: `$code-review Make a code review of the change below.` (Codex selects a skill named after `$`.)
- **Antigravity (`carbon`, or `neon` fallback)**: `Use the code-review skill for the review process and report format. Run any lint/typecheck/test commands via python3 "$HOME/.local/bin/run-check.py" --tail 40 -- <cmd> (do not pipe them to head/grep). Make a code review of the change below.`

The reviewer sees nothing of this conversation, so the rest of the brief must stand alone:

- Repository path(s) and the review scope in `code-review` terms: `branch` with its fixed point, `working-tree`, or `all`. For multiple repositories, list each. In Round 2+, set `scope` strictly to files changed since the previous round plus open findings and invariants to verify (never repeat a full `working-tree`); pass the exact delta diff (from a saved previous-round patch or WIP commit) and, for short verification-only rounds, explicitly forbid re-reading coding standards and files outside that delta.
- Goal of the change: ticket id and its requirement, in your own summary. This is the spec for the Spec axis.
- Agreed constraints, deliberate decisions, and verified codebase bounds, so they are not reported or reopened as defects.
- Already-verified check commands, their pass/fail results already confirmed by the parent (lint/typecheck/tests), and environment bounds for the touched repositories when non-obvious (for example, a working offline `helm template` command when `tidy-deploy` is touched, a 1-line read-only probe command such as `vitest.probe.config.mts`, or unavailable local toolchains like Android SDK/`javac`). For Antigravity/`carbon` reviewers, explicitly instruct them not to rerun heavy full test/build suites or Docker commands already verified by the parent and to stay within the diff and its direct blast radius. List only existing standards files from the project map; never assume `<repo>/AGENTS.md` exists without checking.
- Extra focus from the arguments.
- Instructions: read-only, do not modify files or apply fixes. Number findings `S1`, `S2`, ... Attach `Confidence: N/100` to every finding and drop anything `< 80/100` before reporting. Include a dedicated `Subtraction` section naming exact functions, parameters, flags, fallback branches, wrappers, or redundant tests in the diff that can be deleted without losing required behavior (`Confidence >= 80/100`). With `mode=auto`, add: report only `blocker`/`should` defects (`Confidence >= 80/100`), hard documented-standard violations, and confirmed `Subtraction` candidates; skip unverified `should` hypotheses (`< 80/100`) and optional style/smell nits unless they cause a concrete defect. Answer in Russian.

When preparing a repeat review after an identity or async-state finding was fixed, first run a narrow, read-only [blast-radius](../blast-radius/SKILL.md) pass on the already established invariant, not just the previously flagged line. Include the invariant, affected operations, and current evidence or explicit gaps from that pass in the brief. This does not require another reviewer or a full-suite rerun without a concrete reason, and does not authorize fixes beyond the user's selected scope.

Done when a reader with only the brief and the repository could review the change without guessing its intent.

## 3. Run the reviewer

Run via T3 Code `delegate_task` in the background (load it with `tool_search` if deferred): do not poll, wait for the completion notification, and do not edit the reviewed files while a reviewer runs.

Call `orchestrator_capabilities` once, then `delegate_task` with:

- `task`: the complete brief text (with the matching header from section 2);
- `target`:
  - `gpt`: `{providerInstanceId: "codex", model: <model>, options: {reasoningEffort: <thinking>}}`;
  - `carbon`: `{providerInstanceId: "antigravity_antigravitywork", model: "gemini-4-carbon", options: {thought_level: <thinking>}}`;
- `role: "review"`, `mode: "async"`, a new `clientRequestId` per delegate/round, `title: "review-auto <ticket id> <gpt|carbon> round <n>"`, `toolSummary: "Launch <gpt|carbon> review"` (required by the Antigravity MCP adapter).

The child is not tool-restricted, so note `git status --short` of each reviewed repository before the start and confirm it is unchanged after the reply. After the notification, read the reply from `task_status` and record the `model` and `options` it reports. Every round and every repeat review is a fresh `delegate_task` with the full brief, never `t3_thread_send` to an earlier child. Before `task_cancel` or replacing any delegate, call `task_status`: if it is `completed`, read and triage its reply first; `task_cancel` on a finished task returns `completed` and discards nothing, but the reply stays unread. A timeout, error, or empty reply that is not a GPT quota stop (`usage limit`, `429 Too Many Requests`, or `exceeded retry limit`) is not approval: `task_cancel` the task and start it once more; a second failure is a blocker for the user. Never retry a Codex delegate on `usage limit`, `429 Too Many Requests`, or `exceeded retry limit` (zero retries): follow the GPT quota fallback below immediately. If `delegate_task` or a required provider/model is missing from `orchestrator_capabilities`, report that as a blocker; never substitute another model unasked.

**Parallel Round 1 (sharding and `both`).** On multi-repo changes or large diffs spanning independent slices, split Round 1 `gpt` (or each selected reviewer) into 2-3 parallel `delegate_task` calls (one per repo or independent slice, each including the shared cross-boundary contract) and fix all confirmed findings in one batch. When `reviewer` resolves to `both`, launch `gpt` and `carbon` in **parallel in Round 1** rather than running Carbon after Codex finishes all rounds: triage the faster `gpt` reply read-only (without editing files) while `carbon` finishes, then merge both sets into one fix pass. Keep Round 2+ delta verification to a single fast `gpt` delegate unless an open blocker found specifically by Carbon requires broad-context re-verification.

**GPT quota fallback.** Do not run pre-round shell quota probes (`codex exec`). Instead, before launching a Codex delegate, check the shared marker `~/.cache/review-gpt/quota-until` (single ISO-8601 UTC timestamp, e.g. `2026-11-30T14:42:00Z`): if it exists and is in the future, skip Codex immediately and go straight to the fallback below (with `mode=auto`) or report the quota stop as a blocker (without `mode=auto`). Treat `429 Too Many Requests` and `exceeded retry limit` from Codex identically to `usage limit` (never retry Codex on them). If a Codex child's result, error, or `task_status` reports `usage limit`, `429 Too Many Requests`, or `exceeded retry limit`, first call `task_cancel` on the stopped Codex delegate **before** launching any fallback or making edits/commits in the worktree (so `limit-resume` cannot wake up over a mutating tree), and write the reset timestamp from the error or `+1 hour` UTC (`YYYY-MM-DDTHH:MM:SSZ`) to `~/.cache/review-gpt/quota-until` (creating parent directories if needed). Triage replies of already completed children before the switch (if `carbon` is already running in parallel for `both`, let it finish). Then with `mode=auto`, fall back as a last resort for the interrupted Codex role and later fast rounds to `target: {providerInstanceId: "antigravity_antigravitywork", model: "gemini-4-neon", options: {thought_level: "high"}}` without asking: pass the **full brief of the interrupted round** (do not narrow it to a next-round delta), require live verification of critical paths, add `Use the code-review skill for the review process and report format.`, triage the fallback result before publishing the MR, and report the switch (rounds, model) in the final summary. Without `mode=auto`, report the quota stop as a blocker.

## 4. Triage

Verify every finding against the actual code before judging it, including `Subtraction` candidates and `Confidence`. Report to the user:

- **Стоит исправить**: confirmed problems (`Confidence >= 80/100`) and safe `Subtraction` deletions, with the proposed change.
- **Спорно**: real trade-offs or needs the user's decision, with your view.
- **Отклонить**: false positives, unconfirmed findings (`Confidence < 80/100`), or contradictions of agreed decisions, with the evidence.

Done when every finding sits in exactly one group with its reason. Without `mode=auto`, stop and wait for the user to choose what to fix.

## 5. Auto mode: fix loop

Grade each confirmed finding yourself, whatever label the reviewer gave it:

- **blocker**: the intended case is wrong (`Confidence >= 80/100`).
- **should**: a real bug callers will hit within the goal on realistic inputs or states (`Confidence >= 80/100`).
- **nit**: everything else: findings with verified `Confidence < 80/100`, other paths, unreachable or codebase-absent preconditions, unconfirmed edge cases, small performance costs, extra compatibility, style.

Keep a ledger in the conversation: id, grade, outcome (`fixed`, `declined`, `disputed`, `needs user`), evidence.

1. Fix every open blocker and should by closing the **whole invariant class**, not only the single counterexample cited: enumerate the full domain/state space (all message or event types, sibling paths like `callback` and `refresh`, nested schemas down to the leaves read by callers, both sides of a cross-service boundary) and fix peer sites together. Keep the mechanism small; prefer deleting or narrowing code over a new lock, cache, helper, or option. Apply confirmed safe `Subtraction` deletions (`Confidence >= 80/100`) in the same fix pass, without starting an extra review round for pure deletions that do not alter external contracts. Decline nits (including unconfirmed `should` candidates `< 80/100`) and out-of-goal findings in one line each as follow-ups; do not fix nits or refactor opportunistically mid-loop when that edits behavior or risks another round. A finding that needs a product decision is `needs user`: do not guess it.
2. Disagree with evidence (file:line, test, output) when the finding is wrong. Never agree just to end the loop.
3. Lock each fixed invariant with a permanent test (or live check against the task stand when runtime behavior cannot be mocked honestly), check the fix itself for newly introduced regressions (reactivity/tracking, cleanup/reconnect, degradation consistency across boundaries, and test strength), rerun the checks that cover the fixes, and compare `git diff --shortstat <base>` with the previous round. If review grew the diff beyond the goal, cut first.
4. Start the next round only while a blocker or should is open or a fix changed behavior code. Reuse the round 1 brief and add the ledger, the verbatim full text of still-open findings, the exact delta diff and changed-file list since the previous round (never re-scope to the full working tree), any newly verified codebase bounds, already-verified check/probe commands and environment bounds for the touched repositories (for example, offline `helm template`, a 1-line `vitest.probe.config.mts` probe, or unavailable local toolchains such as Android SDK/`javac` so the reviewer does not re-read standards or guess failing commands), and the instruction: review only code changed since the last round and the open ids; mark each old id `resolved` or `still open: <reason>`.

Budget: 3 rounds. Extend to 5 only for security, permissions, data loss, or state and concurrency, while a blocker or should stays open with evidence. A round with no blocker or should ends the loop; declined nits, comment/format-only fixes, and pure contract-preserving Subtraction deletions need no new round.

Done when the latest round leaves no open blocker or should and the checks pass after the last fix, or the budget ends. Budget end and an item disputed after two replies are not approval: record both sides in 2-3 lines each for the caller's report. If code is edited after the last budgeted round without reviewer re-verification, never mark the item `fixed` or claim all findings are closed: record its status explicitly as `fixed after round N (unverified, budget ended)` in both the final report and the MR description, or run one short verification-only round scoped strictly to the last `still open` item. Return the ledger, rounds run, models, and diff size before and after.
