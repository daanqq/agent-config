---
name: fix-gitlab-mr-review
description: Fix unresolved GitLab merge request review comments on the original MR source branch.
compatibility: Requires git, glab, Python 3, SSH access to GitLab, and repositories under ~/echat or Space services under ~/deploy/env/development/services.
disable-model-invocation: true
---

# Fix GitLab MR review

Treat the MR as the index: derive the project, source branch, target branch, and every unresolved discussion from it instead of asking the user to restate them.

When the request lists several MRs of one task, run sections 1-3 for every MR before editing or asking anything, with a separate `--output` file per MR. Then apply mechanical fixes MR by MR and ask one batched question covering all of them: a decision in one repository often changes another, and every extra round waits for the user.

## 1. Fetch the review

1. Parse the host from the MR URL and run `glab auth status --hostname <host>`.
2. Resolve `scripts/fetch_mr_review.py` relative to this `SKILL.md`, then run:

   ```bash
   python3 <skill-dir>/scripts/fetch_mr_review.py \
     '<mr-url>' --output /tmp/mr-review.json
   ```

   The command validates the required MR metadata before writing the file and
   reports the source branch, target branch, current SHA, and count from the
   `unresolved_discussions` array. Use that exact array for triage; there is no
   `discussions` alias.

3. If `glab` is not authenticated, source `~/.zshrc` only inside a shell subprocess and use an explicitly named GitLab token if one exists; never print token values. If no valid credential is available, ask the user to authenticate `glab`.
4. Stop if the MR metadata cannot be fetched. Do not scrape the HTML page as a silent fallback because truncated or hidden discussions make the review incomplete.

**Completion criterion:** the command succeeds, its summary reports the expected
MR and unresolved count, and `/tmp/mr-review.json` contains every item from
`unresolved_discussions`, including replies.

## 2. Select the checkout

[`task-worktree`](../task-worktree/SKILL.md) decides whether a repository may use a worktree and when to ask before switching an original checkout's branch. Read it first; this section adds the MR-specific steps.

1. **Space services: original checkout only.** If `~/deploy/env/development/services/<repo-name>` exists and its `origin` matches the MR host and project path, fix the MR there. Never create a worktree or a clone under `~/echat` for a Space service, and do not edit an existing one left there by earlier sessions: the stand builds only from the original checkout, so changes elsewhere cannot be checked. Also read `~/deploy/AGENTS.md`.
2. Other repositories live in `~/echat/<repo-name>`. Verify its `origin` matches the MR host and project path; do not trust a matching directory name alone. If it is absent, clone with SSH, never HTTPS:

   ```bash
   git clone git@<host>:<project-path>.git ~/echat/<repo-name>
   ```

3. Fetch the source and target branches without altering the existing checkout.
4. Use the MR's original `source_branch`, usually `feature/*` or `task/*`, not a synthetic `mr-review-*` branch. Inspect `git worktree list`. If a permitted checkout already has the branch, reuse it after verifying its task identity. If the repository is not on the `task-worktree` allowlist, use its original checkout, asking once as `task-worktree` requires if it is on another branch. Otherwise create a worktree on the existing local source branch, or create that branch tracking the remote if absent:

   ```bash
   # Existing local source branch:
   git -C ~/echat/<repo-name> worktree add \
     ~/echat/worktrees/<repo-name>-mr-<iid> <source-branch>

   # Otherwise:
   git -C ~/echat/<repo-name> worktree add --track -b <source-branch> \
     ~/echat/worktrees/<repo-name>-mr-<iid> origin/<source-branch>
   ```

5. Compare the local source branch with the fetched remote. Fast-forward when behind; preserve and inspect local-only task commits when ahead. Stop and ask if histories diverge. Verify an existing destination worktree rather than overwriting it. Never reset, clean, stash, or overwrite another checkout to make room.
6. Treat uncommitted changes already in the selected checkout as the user's, for example a local stand config. Record them with `git status --short`. Do not ask about them unless they touch a file a discussion requires you to edit; then stop and ask. Otherwise leave them as they are, keep them out of your diff checks and any commit, and list them in the report.
7. Read the applicable project instruction files from `~/echat` through the selected repository before editing.

**Completion criterion:** the selected checkout is permitted by `task-worktree`, belongs to the MR, and uses its original source branch. Its relationship to the fetched remote is known; pre-existing changes are recorded and untouched.

## 3. Triage every discussion

Verify before implementing (technical correctness over compliance): never assume a reviewer comment (human or bot) must become a code edit merely because its mechanism is technically real. For each unresolved discussion, read all replies, the positioned file context, and the MR diff against the target branch, and check four materiality gates: (1) introduced or worsened by this MR, (2) realistic reachable trigger in this codebase, (3) material impact (real bug, contract/security/data-loss risk, or documented standard violation), and (4) proportionate effort-to-reward (fix and tests do not add defensive bloat or complexity beyond the risk). Classify it as exactly one of:

- **Mechanical and valid:** one behavior-preserving, proportionate interpretation is evident from code and repository conventions and passes the materiality check. Examples: remove duplication, name a magic value, fix imports/types/formatting, use an established wrapper without changing semantics.
- **Business:** it can change validation, permissions, persisted data, API/protocol/schema contracts, error codes or user-visible errors, dependency-failure handling, ordering, transaction behavior, or product behavior.
- **Ambiguous:** more than one reasonable implementation exists or the reviewer proposes a direction without enough context. Treat this as business.
- **Pushback / won't fix candidate:** technically real, but contrived, pre-existing outside the MR's scope, speculative ("what if in the future"), or poor effort-to-reward (adds defensive guards, abstractions, or tests disproportionate to the risk). Do not silently implement it: route it to the batched question with code evidence and a concise proposed reply arguing why skipping or deferring to a follow-up is better.
- **Outdated or invalid:** current source already addresses it, its premise is false, or the proposed change would regress documented behavior.

Do not classify from the comment text alone. A review suggestion becomes mechanical only after the current code and local conventions establish a single behavior-preserving, proportionate fix. For any discussion touching API responses, error payloads or codes, or dependency-failure handling, record the contract before and after the change first; any change to response schema, status/error codes, or behavior when a dependency fails must be classified as **Business** and moved to the batched question before editing rather than treated as mechanical.

**Completion criterion:** every unresolved discussion has a classification, evidence from current code, an explicit before-and-after contract check for any API-response, error, or dependency-failure discussion (with contract or failure-behavior changes routed to the batched question before editing), and either a concrete fix or a concrete question (including a proposed pushback reply for any `Pushback / won't fix candidate`).

## 4. Apply safe fixes and stop at product decisions

1. Apply all valid mechanical fixes surgically. Search broadly before deleting or declaring anything unused.
2. Do not change business, ambiguous, or pushback/won't-fix discussions silently. Ask the user one batched question, covering every MR of the request, containing:
   - the discussion URL and reviewer request;
   - the current behavior;
   - the plausible options and their consequences (for pushback candidates, why skipping or a follow-up is better plus the proposed reply);
   - your recommended option.
3. After the user decides, implement only the selected behavior.
4. Do not add reactions, resolve threads, post replies, commit, push, rebase, or force-update unless the user explicitly requests that external write.

**Completion criterion:** every valid mechanical discussion is fixed, every business/ambiguous/pushback discussion has an explicit user decision before implementation, and outdated/invalid or declined pushback discussions are documented rather than changed.

## 5. Verify the repair

Run the narrowest relevant checks from repository instructions, then the broader typecheck/lint/test suite justified by the touched files. Always run `git diff --check` and inspect the complete diff against `origin/<source-branch>` for unrelated changes, apart from the pre-existing changes recorded in section 2.

Map each discussion to one of: fixed, awaiting decision, or no change / won't fix with reason. A passing build does not compensate for an unaccounted discussion.

**Completion criterion:** every discussion is accounted for, relevant checks have known results, the diff contains only review-driven changes, and skipped checks are reported with the exact reason.

## 6. Report and optionally publish

Report the checkout path, source branch, changed files, untouched pre-existing changes, discussion-to-fix mapping, validation results, and remaining decisions.

When the user explicitly asks to publish:

1. Fetch `origin/<source-branch>` again and ensure it has not advanced unexpectedly.
2. Stage only the review-driven files, never the pre-existing changes from section 2, and commit with the requested message. Without one, in a Space service under `~/deploy/env/development/services` (see `docs/agent/space-integrations.md`), the commit message is the MR source branch name, as `git log --first-parent --format=%s origin/<target>..HEAD` shows for the earlier task commits.
3. Push to the MR source branch with a normal fast-forward push:

   ```bash
   git push origin HEAD:<source-branch>
   ```

4. Use `--force-with-lease` only when the user explicitly asks for history replacement.

**Completion criterion:** local-only runs leave publication untouched; authorized publication reports the resulting commit SHA and confirms local HEAD matches the remote source branch.

## On request: react or reply to discussions

Treat reactions, replies, and resolving discussions as separate permissions. A request to acknowledge addressed comments does not authorize resolving threads. For a reaction/reply-only request, inspect the current MR and relevant code without creating a worktree or repeating the repair workflow.

### Choose the response for each discussion

Every unresolved discussion gets a response: a reaction, a reply, or both. Report any discussion left without one and the reason. A request for a minimal response shortens the replies; it does not drop them.

- **Reaction only** when the fix is exactly the reviewer's concrete proposal, sits on the commented line, and needs no explanation (for example, adding the requested `fields: ['id']`).
- **Reply** when any of these holds; a thumbs-up may accompany it:
  - the reviewer asked a question, even a rhetorical one such as "оно надо?";
  - the reviewer described a problem and the fix was chosen among options;
  - the fix is partial or deviates from the request or the task spec;
  - the fix adds decisions the reviewer did not state, such as fallbacks, TTLs, or failure behavior;
  - the fix lands away from the commented line: another line, another file, or a removed block;
  - the decision is pushback / won't fix (explain concisely with code evidence; do not add a thumbs-up).
- Thumbs-up acknowledges only requests fully addressed by current code and verification evidence. Leave partial or unverified requests without a reaction and explain them in a reply.

### Link the diff when the fix is elsewhere

When the fix is not on the line the reviewer commented, link each relevant changed line in the pushed commit, so the reviewer lands on the change instead of searching for it. The anchor is GitLab's `line_code`, `<sha1(file path)>_<old line>_<new line>`; generate it instead of computing it by hand:

```bash
git -C <worktree> show <sha> -U3 --format= \
  | python3 <skill-dir>/scripts/diff_line_anchors.py
```

Each output row is `line_code`, path, `+new` or `-old` line number, and text. Link the first line that shows the change (the first added line of a block, or the first removed line of a deletion) as `https://<host>/<project-path>/-/merge_requests/<iid>/diffs?commit_id=<full-sha>#<line_code>`, so it opens inside the MR, with the link on a short phrase inside the sentence, for example `[убрал](<diff-link>)`. GitLab's "changed this line in version N of the diff" system notes use the same `line_code`; when one exists for that line, it must match the script's output.

### Write and publish

- Confirm the acting account with `glab api user --hostname <host>`. Writes use that account, not a separate agent identity.
- Reactions belong to a note within a discussion. Use its note ID, not the discussion ID. With `<project>` set to the numeric project ID or URL-encoded project path, list existing reactions at `projects/<project>/merge_requests/<iid>/notes/<note-id>/award_emoji`. If this account already has `thumbsup`, skip the write; otherwise run:

  ```bash
  glab api 'projects/<project>/merge_requests/<iid>/notes/<note-id>/award_emoji' \
    --hostname <host> --method POST -f name=thumbsup
  ```

- Before posting a reply, read [`gitlab-write`](../gitlab-write/SKILL.md): every reply and amended note starts with its authorship label. Write in the discussion's language, in the tone of a developer answering a colleague. Usually one short paragraph of 1-3 sentences is enough: what changed and, when needed, the evidence or remaining limitation. Add detail only when needed to answer the comment; skip report headings, method-call chains, and a recap of the reviewer's own explanation. Preserve material caveats and distinguish local changes from pushed changes; do not claim reviewer approval. End a reply about pushed changes with the short commit SHA; GitLab links it.
- Show the exact draft to the user before posting, with a link to the discussion. Wait for approval so the user can suggest edits; a request to reply authorizes drafting, not immediate publication. If revised, show the updated draft and wait for approval again.
- To reply inside the existing thread, use `POST projects/<project>/merge_requests/<iid>/discussions/<discussion-id>/notes` with `-f 'body=<reply>'`. Read existing replies before posting to avoid duplicates, and publish only the approved text. System notes such as "changed this line in version N of the diff" come from pushes, not from the reviewer.
- To amend an already posted reply, for example to add diff links, use `PUT projects/<project>/merge_requests/<iid>/discussions/<discussion-id>/notes/<note-id>` with `-f 'body=<reply>'`. The amended text needs the same draft approval.
- Read back reactions or discussion notes after writing. If a request times out, check whether it succeeded before retrying. Report only confirmed writes and any failures.

**Completion criterion:** every unresolved discussion has a confirmed reaction or reply, and every reply about a fix away from the commented line links that line in the commit diff.
