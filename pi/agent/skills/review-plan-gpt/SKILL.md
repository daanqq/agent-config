---
name: review-plan-gpt
description: Get an independent cold second-opinion review of the current implementation plan from a GPT model, then triage the remarks without rewriting the plan.
disable-model-invocation: true
argument-hint: "[model=gpt-6.2-sol] [thinking=high] [extra focus]"
---

Run a read-only plan review through Codex (pi on the CLI route), then triage its remarks for the user. Never revise the plan from the review yourself: the output of this skill is a proposal.

Invoke with `/skill:review-plan-gpt [model=<id>] [thinking=<level>] [extra focus]`, or `$review-plan-gpt` with the same options in T3 Code. Parse options from the user request accompanying the loaded skill.

## 1. Parse arguments

- `model=<id>`: default `gpt-6.2-sol`. The Codex provider takes the bare id; the CLI route prefixes it with `openai-codex/`. Check unknown ids with `orchestrator_capabilities` (`search`) in T3 Code, otherwise `pi --list-models <search>`.
- `thinking=<level>`: default `high`. In T3 Code it is Codex `reasoningEffort` (`low|medium|high|xhigh|max|ultra`); pass it explicitly, because the Codex default is `low`. On the CLI it is pi `--thinking`.
- Any remaining text is an extra review focus.

## 2. Build the reviewer prompt

Take the latest implementation plan from this conversation: the most recent message or messages that lay it out. If there is none, stop and tell the user.

Before building the prompt, turn the problem and the requester's constraints into 3-6 checkable success criteria. Keep them to yourself for triage; they never go into the prompt, so the reviewer's judgement stays unanchored.

The reviewer judges the plan cold: give it the problem and the plan, never how the plan was produced. Build a self-contained prompt containing:

- Repository path(s) to check the plan against.
- The problem: ticket requirement or the user's request, as close to the source wording as possible.
- Constraints fixed by the requester, stated as requirements without rationale.
- The plan, as it currently stands, including its own justifications.
- Extra focus from the arguments.
- Instructions: read-only, do not modify files, rewrite the plan, or implement changes; verify the plan's factual claims against the code before judging the approach; assess freely whether the plan solves the problem and whether a simpler or safer route exists; name the alternative approaches considered and why each was rejected or preferred; say explicitly when nothing significant is found. Answer in Russian.

Leave out the conversation's history: files explored, alternatives discarded, confidence, earlier plan versions, the user's corrections (only their resulting constraints).

Done when a reader with only the prompt and the repository could judge the plan without guessing the problem, and nothing in it reveals how the plan was reached or the success criteria.

## 3. Run the reviewer

Choose the route once per review: **T3 Code** when its `delegate_task` tool is available, otherwise **CLI**. Both routes run in the background: do not poll, wait for the completion notification, and do not modify files while the reviewer runs.

### T3 Code

Call `orchestrator_capabilities` once, then `delegate_task` with:

- `task`: the complete reviewer prompt (no temporary brief file needed);
- `title`: `review-plan-gpt`; `role`: `review`; `mode`: `async`;
- `target`: `{providerInstanceId: "codex", model: <model>, options: {reasoningEffort: <thinking>}}`.

The child works in this thread's checkout and is not restricted to read-only tools, so note `git status --short` of each reviewed repository before the start and confirm it is unchanged after the reply. Read the reply with `task_status` after the completion notification.

### CLI

Write the prompt to a temp file (`mktemp /tmp/review-plan-gpt.XXXXXX.md`) and start from the repository root (background terminal / background process):

```bash
pi -p --no-session --model "openai-codex/$MODEL" --thinking "$THINKING" --tools read,bash @"$BRIEF"
```

stdout contains only the agent's final answer. Delete the brief file once the review is read.

## 4. Triage

Check every remark against the code and the agreed constraints before judging it. Score the plan and each alternative the reviewer names against the success criteria, criterion by criterion; an alternative that beats the plan on some criterion is a remark in its own right. Report to the user in Russian, grouping remarks as:

- **Стоит учесть**: confirmed gaps or errors in the plan, with the proposed plan change.
- **Спорно**: real trade-offs or needs the user's decision, with your view.
- **Отклонить**: false positives or contradictions of agreed constraints, with the evidence.

Done when every remark sits in exactly one group with its reason. If there are no significant remarks, say so explicitly. Then stop and wait for the user to choose what to change in the plan. Do not rewrite the plan or implement changes.
