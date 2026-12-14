---
name: deepseeks
description: Run a parallel DeepSeek Flash research swarm via T3 Code delegate_task across disjoint slices, then synthesize and spot-check losslessly in the parent model. Use only when the user mentions "deepseeks" or another skill (e.g. simplify) composes it.
---

# DeepSeeks

Spend cheap parallel DeepSeek Flash compute for breadth across **disjoint** research slices, then run one lossless strong pass in the parent model for truth. Dispatch workers only through T3 Code `delegate_task`, never Antigravity's native `swarm` tool. For competing solutions to the same problem across strong models, use `arena` instead.

## Runner

Call `orchestrator_capabilities` once, then launch the whole wave in one assistant turn with parallel `delegate_task` calls: in Antigravity via `call_mcp_tool` (`ServerName: "t3-code"`, `ToolName: "delegate_task"`, `Arguments` JSON object), in Codex via direct `delegate_task` tool calls (never 1 worker per turn). Every call must pass `"clientRequestId"`, `"mode": "async"`, `"role": "research"`, `"isolation": "shared"`, `"title"`, `"target"`, and `"task"` (never placeholder `"task"` or `"target": null`):

- **Worker target:** `{"providerInstanceId": "acpRegistry_deepseek_harness", "model": "[\"opencode-go\",\"deepseek-v4.1-flash\"]", "options": {"reasoning_effort": "high"}}`.
- Keep every worker on `acpRegistry_deepseek_harness` (do not mix with `opencode` or `pi`; `dsh-acp-mux` + `dsh-llm-concurrency` already handle multiplexing, concurrency capping, and rate-limit cooldown). If `acpRegistry_deepseek_harness` is missing from `orchestrator_capabilities`, report it as a blocker instead of substituting silently.
- **Wave sizing:** `0` workers (work inline) when a few files or 1-2 queries settle it; typically `3-10` workers; soft cap `<= 12` per wave.
- **Async lifecycle:** launch all workers for the wave in one turn, end the turn, and wait reactively (never poll `task_status` on still-running workers). When a `[completed]` notification arrives, call `task_status` only for that finished `taskId` if its reply is truncated. If a worker drops or fails, retry once with a fresh `clientRequestId`, or record the missing slice explicitly in synthesis.

## Pipeline (Stage 0 and Stage 3 are optional; **never skip Stage 2**)

1. **Stage 0: Frame and recon.** Map the concrete inputs inline (ticket, seed doc, repo or config paths) and carve **strictly non-overlapping** slices with concrete questions and starting points. Only spawn 2-3 quick DeepSeek scouts when walking cold into an unfamiliar large codebase or domain where you cannot yet name the slices. Pick a per-run scratch directory outside project repositories (for example `<artifact-dir>/scratch/deepseeks-<slug>/`) and assign each worker a unique raw report path (`w<N>-<slice>.md`). Done when every slice is disjoint and has concrete seeds and an output path.
2. **Stage 1: Parallel DeepSeek Flash wave.** Launch all slices in one turn (`title: "W<N>: <short slice>"`). Choose non-overlapping lenses that fit the question:
   - *Pre-implementation / codebase / task analysis:* primary code paths and existing repo precedents, external API/specs and hard limits, correctness/edge cases and failure modes, simplify / cut scope, security/legal/operational risks, adversarial/negative search ("prove why this fails").
   - *Global / market / architecture analysis:* disjoint ecosystem segments, prior art and postmortems (what died and why), live verified metrics (`gh search repos` / `gh api`, stars, last push), real engineering critiques, fit with our stack (GitLab, multi-repo, internal constraints).

   In every worker brief, require:
   - Strictly read-only on project repositories (edit no repo files; write only its own assigned scratch report file; start no subagents).
   - Batch independent file reads, shell inspections, and searches into parallel tool calls or a single command instead of 1-tool-per-step loops.
   - Write the complete lossless report (concrete numbers, `file:line` anchors or URLs with dates, verbatim limits/quotes, explicit unknowns, and contradictions up front) to `<scratch-dir>/w<N>-<slice>.md`, then return a compact structured summary plus that file path.
3. **Stage 2: Lossless parent synthesis and verification gate (never skip).** Read every worker's full raw report from disk (or full `task_status` output if a worker did not write its file) without pre-filtering or synthesizing from truncated previews.
   - Spot-check load-bearing claims (high-impact numbers, API limits, `file:line` references, and "X does not exist" assertions) directly against real files, commands, or primary sources before presenting them as fact; label anything still unchecked as an unverified hypothesis.
   - Preserve contradictions between workers instead of smoothing them over, and surface concrete simplification options alongside the direct answer.
   - Deliver concisely in chat or as a Markdown artifact for broad surveys. Keep the scratch reports intact so they can back subpages if the user later asks for a shareable `html-artifact` / `publish-artifact-page`.
4. **Stage 3: Optional verification / spike wave.** When Stage 2 surfaces load-bearing unknowns that reading cannot settle (live API behavior, benchmarks, throwaway prototypes), check 1-2 items inline or run a targeted wave of 2-4 workers (use `isolation: "worktree"` if any spike modifies repo files). If measurements contradict Stage 2, revise the synthesis once and stop as soon as nothing material remains open.

## When to escalate to `t3-workflows`

Use `delegate_task` for ad-hoc interactive analysis. Reach for the `t3-workflows` skill only when the analysis needs:
- recurring or event-triggered runs (`daily`, `every`, `issues.opened`),
- durable multi-hour execution across restarts or human approval gates (`ask(...)` between research and follow-up work), or
- large fan-outs (`> 12-15` workers) that benefit from `Effect.all(..., { concurrency: 5 })`, shared pools (`within(...)`), and typed `Schema` return validation.

## Rules

- **Never report unverified DeepSeek claims:** even for a single lookup, gate high-impact numbers, quotes, and negative assertions through Stage 2 spot-checks or mark them explicitly unverified.
- **Keep project repos untouched:** workers write only to their assigned scratch report path; confirm repo cleanliness (`git status --short`) if in doubt.
- **Keep waiting updates terse:** while an async wave is in flight, a single-line status on arrival is enough.
