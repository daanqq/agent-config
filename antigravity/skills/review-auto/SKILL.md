---
name: review-auto
description: Independent read-only code review (GPT-6.3 Astra or Gemini 4 Carbon) of a change, with an optional bounded fix loop for task-to-mr.
disable-model-invocation: true
argument-hint: "[reviewer=auto|astra|carbon] [mode=auto] [extra focus]"
---

# Independent review

Default to read-only. Only `mode=auto` within an implementation grant permits the parent to fix findings. Review never authorizes publication.

## Choose one reviewer

Use Astra for a simple, well-bounded change. Use Carbon for complex behavior, cross-service contracts, access control, data integrity, migrations, persistent caches, concurrency, lifecycle or release risks. Judge complexity from the behavior and consequences. An explicit `reviewer=astra` or `reviewer=carbon` overrides automatic selection.

Use T3 `delegate_task` with `role=review` and one of these targets:

- **Astra**: `providerInstanceId: "codex"`, `model: "gpt-6.3-astra"`, `options: {reasoningEffort: "medium"}`
- **Carbon**: `providerInstanceId: "antigravity_antigravitywork"`, `model: "gemini-4-carbon"`, `options: {thought_level: "high"}`

Check availability through `orchestrator_capabilities` once per thread. Follow the live tool schema and its waiting instructions. If unavailable, report the missing review without silently switching providers or treating it as passed.

## Review the change as a whole

One reviewer covers all affected repositories together. Give it a fresh request ID and title `review-auto <ticket-or-branch> <astra|carbon> round <1|2>`. Keep the reviewed files stable until it finishes. Check repository status before and after the review.

Include in the brief:

- Start Codex briefs with `$code-review` and Gemini briefs with `Use the code-review skill`; run read-only with no further delegation, edits or external actions.
- The goal, constraints, deliberate tradeoffs, relevant acceptance scenarios and any requested focus.
- Each repository path and exact diff scope including the base or fixed commit, pending edits and cross-service invariants. Exclude unrelated user changes.
- Checks already run and their results. Reuse valid evidence. Request a targeted check only for an unresolved risk.
- Report material regressions with location, reachable trigger and concrete impact. A clean review is fine.

## Decide and verify

Check each finding against the implementation. Distinguish a real introduced regression from a false positive, a pre-existing issue or a low-impact suggestion. In read-only mode report the evidence and stop after one pass.

In auto mode fix confirmed material defects within scope and rerun affected checks. For shared invariants inspect sibling paths and both sides of the contract. Decline other findings with a reason. Escalate unresolved product choices or unsafe fixes.

Stop after a clean pass. Only if a behavioral fix or unresolved material finding needs rechecking, use the same model for one fresh review of the delta and outstanding claims, including prior evidence and objections. **Two rounds total per change**, across all repositories and fixes. No extra design review, parallel shards, Skeptic or tie-breaker. After round two verify fixes locally, disclose any fix without independent recheck, and never treat an unresolved material risk or failed reviewer as approval.

Report the model, rounds, decisions, checks and remaining risks. Return this line to the caller for the final report, with actual counts and combined diff sizes against the same base before and after review. Count each distinct finding once.

`review-auto-stats: reviewer=<astra|carbon> rounds=<1|2> by_reviewer=<astra|carbon>:<fixed>/<wontfix>/<fp> diff_before=+<I1>/-<D1> diff_after=+<I2>/-<D2>`
