# Screenshots on request

The MR and the task carry no screenshots unless the user asks. When asked, use
the PNGs captured during UI verification:

- Upload each with `curl -sS -H @"$H" -F "file=@<png>"
  https://git.esoft.tech/api/v4/projects/<id>/uploads`, where `$H` is a
  `umask 077` temporary file holding `PRIVATE-TOKEN: <glab config get token
  --host git.esoft.tech>`, deleted afterwards. `glab api -F file=@...` returned
  HTTP 400 there. The response's `markdown` is the image link.
- Insert a «Скриншоты» section before `<!-- mr-echat:related -->` (or at the
  end) through `glab api -X PUT projects/<id>/merge_requests/<iid>` with a JSON
  `description`, then read the description back and compare it with the
  expected text. Lay out before/after or multi-view screenshots in a Markdown
  table when appropriate (for example, a two-column `| До | После |` table,
  where GitLab renders each image clickable for full-size view).
- In SpaceHub, put the same links in an artifact on the programming work and
  tell the user they render only for someone logged in to GitLab.
