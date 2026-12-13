# `work-achievement-log` semantic overlay

## Preserve

- Two-file structure (`achievements.md` with headline scoreboard, theme rollups, chronological log, carry-over watch list; `tickets.md` with counts and "why it mattered" + contribution/outcome columns).
- Evidence-first reconstruction from primary sources rather than memory.
- Entry-quality rubric (outcome-first framing, negative findings, influence, reusable methods) and strict boundaries (personal scope, honest attribution, no secrets or confidential payloads, human review before HR submission).

## Replace or omit from upstream

- Remove `README.md` (human-facing GitHub intro not needed by agents).
- Remove Claude Code / `CLAUDE.md` / persistent memory / Windows paths / PowerShell commands and `metadata.hermes` (`work-servicenow`, `confidential-data-handling`) frontmatter fields.
- Remove automatic per-session logging and global standing-rule setup (§2) and monthly/session maintenance rituals (§5); make the skill an on-demand one-shot annual/period collection and self-assessment workflow.
- Replace ServiceNow/IT-ops categories and `<work-folder>\_objectives\FY27\` defaults with fullstack software engineering categories (SpaceHub tasks, GitLab MRs, incidents, architecture/perf/tooling, reviews/influence, reusable outputs) and an out-of-repo personal directory (`~/notes/achievements/<period>/`) with calendar-year default.
- Replace `English only` entry rule with **Russian** output for `achievements.md`, `tickets.md`, and self-assessment drafts (preserving technical terms, `T-ID`s, and links).
- Compress colleague-facing prose into concise agent-facing steps with completion criteria.

## Add beyond upstream

- Concrete local backfill sources: read-only SpaceHub MCP (`sph-issues`: `find_issues`, `get_issue`, `get_merge_requests`), GitLab MRs (`glab`) and `git log --author` across multiple repositories, `session-log` MCP (`sessions_list`, `sessions_search`, `sessions_read`), and local design/incident docs.

## Acceptance

Running the skill on demand collects verified evidence across SpaceHub, GitLab/git, and session logs without adding global standing rules, writes Russian `achievements.md` and `tickets.md` outside working repositories with honest attribution and zero secrets/confidential payloads, and can draft a review-ready Russian self-assessment from the collected rollups.
