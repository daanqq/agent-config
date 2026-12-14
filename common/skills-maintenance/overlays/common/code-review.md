# `code-review` semantic overlay

## Preserve

- Review an explicitly bounded `branch`, `working-tree`, or combined `all` scope, including staged, unstaged, and untracked content where applicable.
- Freeze commit OIDs and record a shared scope manifest so every reviewer sees identical bounds.
- Do not assume a same-name remote branch is the integration base.
- Keep Correctness, Standards, and Spec as separate axes while respecting the active project delegation limit. Only delegate when the user explicitly requests it. No nested reviews.
- Continue Correctness and Standards review when no spec or issue-tracker integration exists, and report Spec coverage as unavailable.

## Replace or omit from upstream

- Remove the requirement to install Matt Pocock's issue-tracker setup before reviewing.
- Run all axes together by default.
- Replace a single three-dot diff assumption with exact commands for each supported scope.

## Add beyond upstream

- A description that activates on any request to review code or a change, so a delegated reviewer loads this skill from a plain request.

Adapted from the Claude Code built-in `/code-review`:

- A Correctness axis with diff-bounded scan (reading enclosing functions for context without auditing pre-existing issues), removed-behavior, and TS/React pitfall angles.
- A finding contract requiring `Severity` (`P0/blocker`, `P1/should`, `P2/nit`, with rare/contrived scenarios capped at `P2/nit` and never `P1/should`), `Confidence: N/100` (with materiality gate dropping `< 80/100`, pre-existing bugs, and technically real but contrived/low-ROI edge cases), `Fix footprint` (`trivial | local | structural`), an explicit Do NOT flag list, no rewritten replacement patches in findings, and section-specific evidence: real post-merge producer and realistic production likelihood without unstated assumptions, quoted rule or smell with concrete cost, quoted spec line, or exact deletable item with behavior-preservation rationale.
- Only the running harness's global instructions and the `CLAUDE.md` / `AGENTS.md` files governing the changed paths as standards sources, flagged only with an exact quoted rule.
- `Reinvented Helper` and `Shallow Fix` in the smell baseline.
- `Restating Comment` in the smell baseline: an added comment that retells the code.
- An optional `## Subtraction` report section (omitted when clean) collecting exact deletable functions, parameters, flags, fallback branches, wrappers, restating comments, and redundant tests without losing required behavior.
- A parent/standalone verification pass using a refutation mindset (default to DROP unless all 4 materiality/ROI gates pass; delegated reviewers emit `CANDIDATE` findings without self-stamping `CONFIRMED`) with CONFIRMED / PLAUSIBLE / REFUTED-NON-MATERIAL verdicts, then per-section dedup and severity order. Avoid arbitrary finding quotas.

## Acceptance

Every finding must belong to the captured scope, use the actual artifacts, cite the relevant standard or requirement when available, and avoid duplicate reporting across axes.
