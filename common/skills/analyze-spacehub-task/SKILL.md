---
name: analyze-spacehub-task
description: Analyze an ESOFT SpaceHub task against the codebase, read-only. Use for analysis or planning requests containing a T-ID or SpaceHub task URL.
---

# Analyze SpaceHub Task

Keep the work strictly read-only unless the user explicitly asks to implement.

1. **Read the task and its programming work(s)** via SpaceHub MCP (`get_issue` on `T-<digits>` and every child work with `activity: Программирование`, per [`fetch-spacehub-task`](../fetch-spacehub-task/SKILL.md)). Analyze descriptions, artifacts, and comments together: when the task and its programming work disagree, the programming work wins for implementation and the disagreement must be reported. Videos and non-image attachments are not served via MCP (`/files/<uuid>` returns login HTML): ask the user directly instead of trying browser workarounds.
2. **Apply task-specific checks before concluding:** read [`references/analysis-checks.md`](references/analysis-checks.md) when the analysis relies on spatial claims from screenshots/video or proposes custom UI over a mobile WebView.
3. **Delegate without double-fetching:** if delegating Figma or other read-only research after fetching the task, save a short `/tmp` context summary and pass its path so the delegate does not refetch SpaceHub.
4. **Confirm scope before editing:** when proposing an implementation plan, explicitly list every affected repository (including Space services under `~/deploy/env/development/services/`) and confirm scope with the user before starting the first MR.

When the user requests implementation, follow [`task-worktree`](../task-worktree/SKILL.md) for branch naming and checkout isolation. If work for the same ticket was already transferred to an original checkout, continue there on its established task branch rather than opening a second worktree.
