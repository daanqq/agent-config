---
name: task-worktree
description: Branch naming (`feature/T-`, `task/T-`) and Git worktree isolation rules for SpaceHub tasks. Use before creating a task branch or choosing where to edit.
---

# Task Worktree

Follow the branch contract for every new task branch. Do not rename historical branches, overwrite unrelated user changes, or drop an existing worktree just to enforce new naming.

## Branch contract

- **Integration target (`master`/`main`):** always use `feature/T-<task-id>`, regardless of task class (bug or feature) or repository count. Always use task `T-ID`s, never work `J-ID`s. Multiple repositories sharing one feature `T-ID` is normal, not decomposition.
- **Decomposed subtask (`task/T-<child-task-id>`):** use only when the user explicitly asks to split one feature into several task branches AND the parent SpaceHub task contains more than one programming work (verify via SpaceHub MCP; multiple works alone do not authorize splitting, and do not silently count nested tasks or non-programming works). Branch from the named parent `feature/T-<parent-id>` and target its MR to that parent, not `master`/`main`. Never invent child `T-ID`s or derive them from `J-ID`s.
- **Hotfix branch:** still `feature/T-<task-id>`, cut from the latest release branch with `git switch --no-track -c feature/T-<task-id> origin/release-<version>` (without `--no-track`, a plain push targets the release branch). Target the MR to `hotfix/<version>`, or to the release branch until `hotfix/<version>` exists.

## Where to work

### Inside a T3 Code metarepo worktree (`~/.t3/worktrees/echat/<slug>/`)

T3 Code (`~/echat/t3.json`) already provides isolated worktrees for the 8 core repositories (`tidy-client`, `tidy-rest`, `tidy-server`, `tidy-adm`, `tidy-proto`, `miniapp`, `esoft-rn-monorepo`, `echat-desktop-app`).

- Work directly inside `./<repository>` so T3 tracks changes across all modified repositories in its Changes UI.
- Rename any auto-generated `t3/...` branch to the contract branch (`feature/T-<id>` or `task/T-<id>`) in each modified child repository before committing or opening an MR, and leave the metarepo root clean.
- Never launch a task thread with `workspaceStrategy: "worktree"` on a single subproject (`tidy-client`, `tidy-rest`, etc.): that cuts the session and its reviewers off from `~/echat/AGENTS.md`, `~/echat/docs/agent/coding-standards/`, and `~/echat/.agents/skills/`. If a session still lands in a single-repo worktree (for example after Context Handoff), read rules from `/home/user/echat/AGENTS.md` and run stands via `/home/user/echat/echat-stand/bin/echat-stand`.

### Outside T3 or in excluded repositories

- **No worktrees allowed:** Space services under `~/deploy/env/development/services/` and repositories outside the 4 below (`ignoreRepositories` in `t3.json`) always work in their original checkout because their stands build only from it. If that checkout has unrelated changes, is on another branch, or serves a stand, ask the user once before switching it; do not create a worktree instead.
- **Manual worktrees allowed** only for `tidy-client`, `tidy-rest`, `tidy-server`, and `tidy-proto` under `~/echat/worktrees/<repository>-T-<task-id>` when isolation is requested or the original checkout is on another branch, dirty, or serving a running stand (`echat-stand status` / `devtask status`). If the original checkout is clean, on its base branch, and serves no stand, you may use it directly.

## Dependencies

Install missing or outdated dependencies from the existing lockfile (`echat-stand deps <repo>...` for hardlink-cached JS deps, or lockfile sync) before running checks. Never delete or recreate `node_modules` or `build/` in a checkout currently serving a running stand, and do not modify package manifests or lockfiles unless the task requires it.
