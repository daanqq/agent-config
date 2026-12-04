![pi-config screenshot](https://iili.io/nnqm374.png)
# pi-config

Personal configuration for the `pi` coding agent.

## Usage requirements

- Tailscale connected with MagicDNS enabled and access to https://new.tail354056.ts.net for CLIProxyAPI models and the `cliproxy-quota` management API

## Extensions

| Extension | Description | Commands |
| --- | --- | --- |
| `00-ui-00-transition.ts` | Buffers terminal output during TUI session transitions until resources are ready. | — |
| `00-ui-editor.ts` | Standard editor with the session name and a clickable SpaceHub task ID in the top border. Remembers the first user-provided task URL across reloads; later links are ignored unless explicitly replaced. | `/taskurl <URL>` |
| `00-ui-footer.ts` | Compact two-line status footer. | — |
| `00-ui-header.ts` | Theme-aware gradient header. | — |
| `agent-pulse.ts` | Agent activity and elapsed-time indicator. | — |
| `apply-patch/` | Adds the Codex-style `apply_patch` tool. | — |
| `auto-session-name/` | Names new sessions in English after the first completed response; uses `New session` if generation fails. | — |
| `background-terminals/` | Runs session-scoped background shell processes with captured output. | `/ps` |
| `balance.ts` | Shows DeepSeek and OpenRouter balances. | `/deepseek:balance`, `/openrouter:balance` |
| `cliproxy-quota/` | Shows combined and per-account Codex quotas through CLIProxyAPI. | `/cliproxy:quota`, `/statuses` |
| `codex-gpt62-prompt/` | Adds model-specific instructions to outgoing GPT-6.2 Sol and Astra requests. | |
| `codex-native-compaction.ts` | Compacts OpenAI Codex sessions with the native encrypted server checkpoint instead of a text summary. | — |
| `context-limit-warning.ts` | Warns when context exceeds 128k tokens. | — |
| `grep-literal-glob.ts` | Guards `bash` and `bg_start` calls via the `grep-literal-glob` hook binary (quotes unquoted grep globs, blocks masked check pipes and unsafe log/worktree commands). | - |
| `mr-echat.ts` | Commits, pushes, and creates EChat merge requests. | `/mr-echat [--name=<ветка>]` |
| `pi-paste.ts` | Restores long pasted text after a repeated paste. | — |
| `session-delete.ts` | Deletes the current session safely. | `/delete` |
| `shake.ts` | Removes bulky content from session context. | `/shake` |
| `skill-dollar.ts` | Expands `$skill-name` references. | `$<skill-name>` |
| `subagents/` | Runs background agents. | `/subagents`, `/btw` |
| `system-info.ts` | Adds runtime system information to the agent system prompt. | — |
| `token-efficiency.ts` | Records per-request usage, estimated context sources, active tool loadout, and tool errors outside the model context. | — |
| `zsh.ts` | Runs user shell commands through zsh. | — |

## Pi-only skills

`background-terminals` guides use of the background process tools. It is linked
only to `~/.pi/agent/skills/`, so Pi discovers it globally without exposing it
through the shared `~/.agents/skills/` or Claude skill directories.

## Local commands

| Command | Purpose |
| --- | --- |
| `make dep` | Installs all dependencies for the local extension packages. |
