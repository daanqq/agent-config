---
name: mr-space
description: Commit message and merge request title for Space (Космос) service repositories under ~/deploy/env/development/services (GitLab group `ecosystem`). Use before committing to one of them or opening its merge request.
---

# Space commit and MR title

Space repositories name the work by its branch, not by a summary of the change:

- **Commit message**: exactly the branch name, one line, no body. For example `feature/T-3052` or `hotfix/T-3052`.
- **MR title**: the same branch name, `feature/T-3052` or `hotfix/T-3052`.
- **Hotfix branch and target**: cut `hotfix/T-<id>` from `origin/stage` (`git switch --no-track -c hotfix/T-<id> origin/stage`) and target `stage`, not `develop` or `release-*`.

The EChat format `<summary> #T-<id>` from `mr-echat` does not apply here.

## Opening the MR

Prefer `glab mr create --source-branch <branch> --target-branch <target> --title <branch> --description "<description>" --yes`. If you use `glab api -X POST projects/:id/merge_requests --input -` with a JSON payload on stdin, always include `-H "Content-Type: application/json"` (without it GitLab returns HTTP 415).
