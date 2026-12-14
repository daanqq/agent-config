---
name: review-auto
description: Independent read-only code review (GPT-6.3 Astra or Gemini 4 Carbon) of a change, with an optional bounded fix loop for task-to-mr.
disable-model-invocation: true
argument-hint: "[reviewer=auto|astra|carbon] [mode=auto] [extra focus]"
---

# Independent review

Default to read-only. Only `mode=auto` within an implementation grant permits the parent to fix findings. Review never authorizes publication.

## Choose one reviewer

Use Astra for a simple, well-bounded change. Use Carbon for complex behavior, cross-service contracts, shared state, access control, data integrity, migrations, persistent caches, concurrency, lifecycle or release risks. Judge complexity from the behavior and consequences. An explicit `reviewer=astra` or `reviewer=carbon` overrides automatic selection. When Carbon is selected, include an integrated out-of-diff blast-radius pass in the same review instead of running a separate blast-radius step.

Use T3 `delegate_task` with `role=review` and one of these targets:

- **Astra**: `providerInstanceId: "codex"`, `model: "gpt-6.3-astra"`, `options: {reasoningEffort: "medium"}`
- **Carbon**: `providerInstanceId: "antigravity_antigravitywork"`, `model: "gemini-4-carbon"`, `options: {thought_level: "high"}`

Check availability through `orchestrator_capabilities` once per thread. Follow the live tool schema and its waiting instructions. If unavailable, report the missing review without silently switching providers or treating it as passed.

## Review the change as a whole

One reviewer covers all affected repositories together. Give it a fresh request ID and title `review-auto <ticket-or-branch> <astra|carbon> round <1|2>`. Keep the reviewed files stable until it finishes. Check repository status before and after the review.

Include in the brief:

- Start Codex briefs with `$code-review` and Gemini briefs with `Use the code-review skill`; run read-only with no further delegation, edits or external actions.
- The goal, constraints, deliberate tradeoffs, relevant acceptance scenarios and any requested focus.
- Production boundaries and non-goals (2-3 lines): actual runtime/concurrency model, trusted boundaries already validated upstream, deliberate simplifications and explicit non-goals.
- Each repository path and exact diff scope including the base or fixed commit, pending edits and cross-service invariants. Exclude unrelated user changes.
- Checks already run and their results. Reuse valid evidence. Request a targeted check only for an unresolved risk.
- Report candidate material regressions with location, real producer, reachable trigger, concrete impact and estimated fix footprint (`trivial | local | structural`), leaving final confirmation to the parent. Zero findings is the expected result on a clean, proportionate diff.
- **When reviewing with Carbon (integrated blast-radius pass):** alongside the standard review, trace out-of-diff blast radius across affected services (callers, sibling paths, wire or persisted shapes, pinned dependency sources/patches, async teardown/retries, and old/new release combinations). Identify the 1-2 load-bearing safety facts the change depends on, prove each as far as the read-only environment allows (source `file:line`, step-by-step failure trace, or a throwaway executable check under `/tmp` without editing repo files), and explicitly mark any unverified safety fact as `UNPROVEN`.

## Decide and verify

Treat every reviewer finding (including its `Severity`, `Confidence` and any verdict label) as an unverified hypothesis, not a TODO. Never implement a fix merely because a failure mechanism is technically possible.

Verify each finding yourself against the code and classify it into exactly one outcome:

- **Fix (in-scope material defect)**: passes all four gates: (1) introduced or worsened by this change, (2) a real producer in the post-merge system generates the triggering input/state on a supported production flow (not a synthetic input, hypothetical future caller or unused deployment topology), (3) material impact (wrong user-visible behavior, contract/security/data-loss risk or real production crash) and (4) proportionate complexity cost (the minimal fix does not add defensive branches, flags, locks, caches, wrappers or mock-heavy tests disproportionate to real-world likelihood).
- **Wontfix (accepted risk / low ROI)**: technically real, but contrived, near-zero production likelihood, speculative or the fix meaningfully increases code or mental complexity relative to the risk. Do not implement it; record a one-line rationale (risk vs complexity cost) in the report and MR notes.
- **False positive / pre-existing**: premise is wrong, already guarded or pre-existing outside this change's contract. Decline with `file:line` evidence.
- **Escalate**: unresolved product choice, unsafe fix or a real high-impact risk whose only clean fix requires structural refactoring or >50% diff growth beyond the task goal.

In read-only mode report the evidence and stop after one pass.

In `mode=auto` apply only **Fix** items (plus trivial, behavior-preserving `Subtraction` deletions without triggering a new round) and rerun affected checks. Keep every fix minimal: prefer deleting or narrowing over adding guards, flags, options, caches or abstractions. For shared invariants inspect sibling paths and both sides of the contract only when they share the same confirmed real trigger. Check `git diff --shortstat <base>` after fixes: if review-driven edits noticeably grow the diff or complexity for an edge case, cut back or downgrade to `wontfix` instead of ratcheting complexity.

Stop after a clean pass. Only if a behavioral fix or undecided material finding needs rechecking, use the same model for one fresh review of the delta and outstanding claims, including prior evidence and objections. **Two rounds total per change**, across all repositories and fixes. No extra design review, parallel shards, Skeptic or tie-breaker. After round two verify fixes locally and disclose any fix without independent recheck. A `wontfix` decision with recorded evidence is a resolved decision, not an unresolved material risk; only undecided or unverified high-impact risks (or a failed reviewer) block approval.

Report the model, rounds, decisions, checks and remaining risks. Return this line to the caller for the final report, with actual counts and combined diff sizes against the same base before and after review. Count each distinct finding once.

`review-auto-stats: reviewer=<astra|carbon> rounds=<1|2> by_reviewer=<astra|carbon>:<fixed>/<wontfix>/<fp> diff_before=+<I1>/-<D1> diff_after=+<I2>/-<D2>`
