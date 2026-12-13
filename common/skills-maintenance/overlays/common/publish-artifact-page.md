# `publish-artifact-page` semantic overlay

## Preserve

- GitLab project `tidy/artifacts` (`id: 2800`, host `git.esoft.tech`, branch `main`), `public/<slug>/index.html` layout, API auth order (`glab` then `$GITLAB_TOKEN`), and [No API access] fallback.
- All step 3 safety checks (root-relative paths, local relative refs, external resources, secret-looking strings, personal data, size > 20 MB, unreviewed embedded media).
- Exact `new` vs `update` slug resolution, commit creation, pipeline verification, and served SHA-256 verification.

## Replace from upstream

- **Step 5 (Confirm):** when the user's initial request already explicitly asks to publish, release, share, or update the page, proceed straight to step 6 without asking «Публикуем?» / «Обновляем?» as long as there are no step 3 blockers, no secrets/personal-data/size/unreviewed-media warnings, and no file/mode/slug ambiguity. Keep mandatory confirmation whenever any of those risks or ambiguities is present, or when publishing was not explicitly requested.
- **Step 1 (Version) & Step 8 (Report):** adopt upstream changes to API endpoints, checks, or publish mechanics, while preserving the local step 5/8 auto-publish rule and reporting upstream drift rather than silently overwriting the customized local copy.

## Acceptance

- Explicit publish/update requests on clean, unambiguous HTML files publish end-to-end in one pass and report the verified URL plus brief check summary.
- Any blocker, security/PII/media/size warning, ambiguity, or unrequested publish still stops at step 5 for explicit user confirmation.
