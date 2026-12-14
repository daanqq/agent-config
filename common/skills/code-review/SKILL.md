---
name: code-review
description: Review branch, PR, or working-tree changes for bugs, repository standards, and the available task specification. Use when asked to review code or a change, including review since a fixed point.
---

Three-axis review of an explicitly bounded change, plus an explicit **Subtraction** pass:

- **Correctness**: does the change introduce or re-expose a bug?
- **Standards**: does the code conform to this repo's documented coding standards?
- **Spec**: does the code faithfully implement the originating issue / spec?
- **Subtraction**: which functions, parameters, flags, fallback branches, wrappers, or tests in the diff can be deleted without losing required behavior?

Review the full scope yourself. Keep the sections separate in the report. Do not recruit more reviewers unless the user specifically asks. A delegated reviewer never delegates further.

## Process

### 1. Pin the review scope

Use an explicit repository path for Git commands. Resolve the request into one scope and state it before reviewing:

- `branch`: committed changes from the merge-base of the fixed point and captured `HEAD` to that captured head.
- `working-tree`: staged and unstaged changes relative to `HEAD`, plus untracked files. No branch base is needed.
- `all`: the combined current change from the branch merge-base through the working tree, plus untracked files.

Use the user's explicit scope first. Otherwise, a branch or MR request selects `branch`, a local/WIP request selects `working-tree`, and a request including committed and pending work selects `all`. Derive the fixed point from the request, earlier context, or authoritative MR target metadata. Do not assume a same-name remote tracking branch is the integration base. Ask only when materially different scopes or branch bases remain plausible; continue an independently authorized review portion while waiting.

Capture `git rev-parse --verify HEAD`, `git status --short`, and `git ls-files --others --exclude-standard`. For `branch` or `all`, resolve the fixed point to a commit, compute `git merge-base <fixed-point-oid> <head-oid>`, and capture `git log <merge-base>..<head-oid> --oneline`.

Use these exact bounds in reviewer inputs:

- `branch`: `git diff <merge-base> <head-oid>`; exclude pending and untracked files.
- `working-tree`: inspect `git diff --cached` and `git diff` for staged and unstaged changes, and `git diff <head-oid>` for their net result. Read every in-scope untracked file explicitly.
- `all`: use `git diff <merge-base>` for the combined net result. Inspect branch history and staged/unstaged diffs as context, and read every in-scope untracked file explicitly. Report each issue once, against the combined change.

Record commands, resolved commits, changed files, and untracked paths as the shared scope manifest. Pending files are not frozen by capturing `HEAD`; check for concurrent changes before aggregation and refresh affected evidence if needed. For a repository without `HEAD`, review initial staged and untracked content as `working-tree`; branch comparison is unavailable.

An invalid required ref or unavailable merge-base blocks that comparison, not a separately authorized working-tree review. An empty tracked diff is not an empty review when in-scope untracked files remain. If the complete scope is empty, report that without spawning reviewers.

### 2. Identify the spec source

Look for the originating spec, in this order:

1. The user's task description, supplied spec, or task context already available in the conversation.
2. Issue references in commit messages or MR metadata, using `docs/agents/issue-tracker.md` when present or an available read-only tracker integration. Missing integration guidance does not require setup before review.
3. A spec file under `docs/`, `specs/`, or `.scratch/` matching the branch name or feature.
4. If no spec is available, continue Correctness and Standards review. Report Spec coverage as unavailable rather than inventing requirements. Ask for a missing requirement only when it materially changes a finding, without blocking unrelated review.

### 3. Identify the standards sources

Anything in the repo that documents how code should be written, such as `CODING_STANDARDS.md` or `CONTRIBUTING.md`, plus the agent instruction files that govern the changed code: only the running harness’s global instructions (Codex, Gemini, DSH, Pi or Claude Code), the repo-root `CLAUDE.md` or `AGENTS.md`, and any `CLAUDE.md`, `CLAUDE.local.md`, or `AGENTS.md` in an ancestor directory of a changed file. A directory's file applies only to files at or below it. Flag an instruction-file violation only when you can quote the exact rule and the exact line that breaks it.

Use the project's conventions. Treat smells as heuristics and report only concrete costs the tooling misses. Look for an existing equivalent before accepting a Reinvented Helper, a missed invariant behind a Shallow Fix, or a Restating Comment that repeats the code. Cite the applicable rule or the affected code.

### 4. Review every axis within the available budget

Every finding follows the **finding contract**: `file:line`, `Severity` (`P0/blocker`, `P1/should`, `P2/nit`), a one-sentence summary, `Confidence: N/100`, `Fix footprint` (`trivial | local | structural`), and its section's evidence. Describe the defect and trigger; do **not** write rewritten replacement code or full patches in findings (reviewer patches increase downstream overcorrection).

- **Materiality & confidence gate (`>= 80/100`)**: report only issues introduced or worsened by this diff that a senior engineer would want fixed in this change. `90-100` = verified defect introduced by the diff with a real producer on a supported flow and material impact, or safely deletable code; `80-89` = high-confidence realistic failure with clear impact and positive fix ROI; `<= 79` (including technically real but contrived, low-impact, or future-hypothetical edge cases and pre-existing bugs) -> drop before reporting (for serious pre-existing risks, add at most one non-blocking line under `Follow-ups`). Zero findings is the expected result on a clean, proportionate diff; prefer one strong finding over several weak ones.
- **Severity calibration**: `P0/blocker` is reserved for universal breakage that does not depend on special inputs/assumptions, or severe security/data-loss risk on a real flow; if an issue requires a narrow, rare, or contrived scenario to trigger and does not cause severe security or data-loss impact on a real production flow, grade it at most `P2/nit` (or drop it). Never label a rare edge case or a finding without a named real producer as `P1/should`. Between two tiers, take the lower.
- **Do NOT flag**: theoretical races outside the service's actual concurrency/deployment model; defensive null/type checks on already-narrowed or trusted internal call paths; speculative "what if a future caller..." compatibility guards; assertions/guards for unreachable states or synthetic tests solely to cover unreachable branches; pre-existing bugs or style/lint nits already enforced by tooling.
- **Evidence by section**: Correctness must name the **real producer** of the triggering input/state in the post-merge system (exact caller, writer, migration, or client), realistic production likelihood, and the observable wrong output, crash, or data/security failure (if no real producer is shown, downgrade to `P2/nit` conditional risk or drop). Standards needs the quoted rule or named smell plus the concrete cost (what is duplicated, harder to change, or broken). Spec needs the quoted spec line. Subtraction names the exact symbol, parameter, flag, fallback branch, wrapper, or test to delete and why required behavior still holds.

Review the same scope on every axis. Inspect the diff in context, including removed behavior, error paths, async state, React lifecycles and immediate callers. Check shared invariants across the affected repositories. Compare requirements with actual behavior, identify omissions and unnecessary scope, and support deletion candidates with evidence that required behavior survives.

If the spec is missing, skip the Spec axis and note this in the final report. Inspect the actual in-scope artifacts and applicable immediate callers. Reuse current verification evidence under the active project instructions; neither an extra reviewer nor a repeated test is mandatory merely because a review was delegated.

### 5. Verify (parent / standalone pass)

When this skill runs inside a delegated reviewer, do **not** self-stamp `CONFIRMED`: apply the gates above, drop anything below `80/100` or on the Do NOT flag list, and return the surviving items as `CANDIDATE` findings (with `Producer`, `Fix footprint`, and `Confidence`) so the parent runs independent verification.

When running standalone (parent or direct user review), verify every finding against the actual code with a **refutation mindset** (default to `DROP` until proven material): try to disprove the mechanism or show it is pre-existing, contrived, or poor effort-to-reward, recalculate `Confidence`, and assign one verdict:

- **CONFIRMED**: passes all four gates: (1) introduced or worsened by this diff, (2) a real producer in the post-merge system reaches the trigger on a supported production flow without unstated assumptions, (3) material impact (wrong user-visible behavior, contract break, crash, data loss, or security risk) or safe Subtraction deletion, and (4) `Fix footprint` is proportionate to the real-world likelihood and impact. Quote the line.
- **PLAUSIBLE**: the mechanism is real but the trigger is uncertain (timing, environment, configuration). Keep only for severe risks (security, data loss, critical-path crash) at `Confidence >= 80/100`; otherwise drop.
- **REFUTED / NON-MATERIAL**: the code doesn't say that, a guard or invariant already handles it, the issue is pre-existing, or it is a technically real but contrived/low-impact edge case whose fix adds disproportionate complexity or tests. Quote the line or explain the disproportion.

A rare path is worth keeping only when its consequence is severe (security, data loss/corruption, or crash on a real production flow), not merely because a synthetic input can reach it. Drop `REFUTED / NON-MATERIAL` findings and anything whose verified `Confidence` is `< 80/100`; keep the verdict and score on the rest.

### 6. Aggregate

Within each section, merge findings that point at the same line and mechanism, keeping the most concrete; keep only findings with `Confidence >= 80/100`; order by severity with CONFIRMED before PLAUSIBLE at equal severity. Report a defect found by two sections once, under the section whose evidence is strongest (put pure deletion candidates under `## Subtraction`).

Present the reports under `## Correctness`, `## Standards`, `## Spec`, and (only when concrete safe deletion candidates exist) `## Subtraction` headings, verbatim or lightly cleaned. Omit empty `## Subtraction` rather than inventing deletions on a clean diff. Do **not** merge or rerank findings across axes, because the axes are deliberately separate (see _Why separate axes_).

End with a one-line summary: total findings per section, and the worst issue _within each axis_ (if any). Don't pick a single winner across axes: that's the reranking the separation exists to prevent.

## Why separate axes

A change can pass one axis and fail another:

- Code that follows every standard and requirement but crashes on an empty list → **Correctness fail.**
- Code that follows every standard but implements the wrong thing → **Standards pass, Spec fail.**
- Code that does exactly what the issue asked but breaks the project's conventions → **Spec pass, Standards fail.**

Reporting them separately stops one axis from masking another.
