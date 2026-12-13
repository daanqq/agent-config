---
name: figma-mcp
description: Read Figma designs, frames, and nodes from Antigravity ACP by delegating to Codex (where Figma MCP works). Use whenever a task references a Figma URL or design spec.
---

# Reading Figma from Antigravity ACP

Figma MCP does not work directly in Antigravity ACP due to OAuth limitations.

To inspect Figma designs, frames, styles, or node details:
1. Delegate a read-only task (`role: "research"`) to the `codex` provider via `call_mcp_tool` with `ServerName: "t3-code"` and `ToolName: "delegate_task"` (schema in `mcp/t3-code/delegate_task.json`; Codex has `https://mcp.figma.com/mcp` configured).
2. Include the Figma URL(s) and the exact design questions to answer (layout, tokens, spacing, states, copy, screenshots if needed).
3. If the task context has already been fetched (for example `task-context.md`), pass its path in the brief so the Codex delegate does not re-fetch SpaceHub.
