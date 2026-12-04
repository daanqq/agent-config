---
name: arena
description: Run N parallel competing designs or worktree implementations across models, compare them against a rubric, and synthesize the best solution. Manual invocation only.
argument-hint: "[mode=design|code] [n=2|3] <problem or design question>"
disable-model-invocation: true
---

# Arena

Explore competing solutions in parallel when a non-trivial task has several plausible shapes and the first attempt could lock in the wrong architecture.

## Arguments

- `mode=design` (default): read-only competing architectural plans or approach proposals. Fast, no file edits.
- `mode=code`: competing implementations + tests in isolated checkouts (`delegate_task` with `isolation: "worktree"`), with cross-testing between candidates.
- `n=2` (default) or `n=3`: number of candidates.
- Remaining text: the problem, constraints, or explicit design directions to pit against each other.

## Runners

Call `orchestrator_capabilities` once, then launch all candidates in parallel via `delegate_task` (`mode: "async"`, fresh `clientRequestId` per candidate):

- Default `n=2` (cross-provider):
  1. `{providerInstanceId: "codex", model: "gpt-6.2-sol", options: {reasoningEffort: "high"}}`
  2. `{providerInstanceId: "antigravity_antigravitywork", model: "gemini-4-carbon", options: {thought_level: "high"}}`
- For `n=3`, add `{providerInstanceId: "antigravity_antigravitywork", model: "gemini-4-neon", options: {thought_level: "high"}}` or assign distinct design directions explicitly requested by the user.
- If a required provider/model is missing, report it as a blocker instead of silently substituting.

## Phases

1. **Frame.** Write down:
   - the exact artifact each candidate must produce (`mode=design`: concise design proposal with boundaries, state/invariants, failure modes, and trade-offs; `mode=code`: working implementation + focused tests);
   - shared grounding paths (for example `task-context.md` and key files) and hard constraints;
   - a private rubric of 3-5 concrete, gradeable criteria (correctness/invariants, simplicity/surface area, blast radius, extensibility, performance). Keep the rubric out of the candidate prompts so candidates solve the problem instead of gaming the score.
2. **Fan out.** Spawn all N delegates in one turn (`role: "design"` for `mode=design`, `role: "implementation"` and `isolation: "worktree"` for `mode=code`). Give every candidate the same problem, grounding, and constraints (unless the user asked to test distinct directions), and require a brief rationale naming alternatives it considered and rejected. If a candidate fails or produces no output, proceed with N-1 and note the dropout.
3. **Evaluate (do not wait idle).** As faster candidates finish, read and score them against the rubric criterion by criterion while slower ones still run (never edit the shared workspace while a read-only candidate runs). In `mode=code`:
   - run each candidate's own checks in its worktree;
   - **cross-test**: run candidate A's behavioral tests against candidate B's implementation and vice versa to surface hidden assumptions and edge cases objectively.
   If the top two candidates feel tied or ambiguous, optionally run one read-only cross-judge from a provider other than yours to score them by label against the rubric.
4. **Pick and graft.** Choose one base: prefer the cleaner boundary, smaller API, and simpler mental model that satisfies all invariants. Walk losing candidates once for at most 1-2 genuinely stronger ideas (an invariant check, edge case, or simplification) and fold them in by hand so the result stays coherent. Never average two incompatible architectures. If all candidates converge on one shape, adopt the consensus without grafting; if they diverge because the requirement is underspecified, stop and ask the user.
5. **Deliver.**
   - `mode=design`: keep the workspace read-only. Present a rubric comparison table, the chosen base and why, grafted ideas with source candidate, rejected ideas with reasons, and the final synthesized plan; wait for user confirmation before implementing.
   - `mode=code`: apply the synthesized solution in the active workspace, run the full relevant checks (including the strongest cross-tests), report the comparison/grafts/verification, and note any temporary candidate worktrees/branches left to clean up.
