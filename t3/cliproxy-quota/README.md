# Codex pool in T3 Code

This loopback service shares Pi's five-minute CLIProxy quota cache. It exposes
the same Codex pool to the `pi` and `pi_freehand` instances. Each period shows
the mean remaining percentage across reporting subscriptions, assuming equal
capacity. A suffix such as `(2/3)` marks incomplete coverage. The reset time
is the next individual reset in that period.

## Install on this machine

Use the checkout at `~/agent-config`, Node.js 22.18+ at `/usr/bin/node`, and
Pi's private `~/.pi/agent/secrets/cliproxy-management.json` configuration.

```sh
systemctl --user enable --now "$HOME/agent-config/t3/cliproxy-quota/t3-cliproxy-quota.service"
curl -fsS http://127.0.0.1:18743/quota
```

In T3 Code, open **Settings → Providers → Usage providers → Add HTTP source**.
Use `http://127.0.0.1:18743/quota` with no token. Enable **Usage limits** in
the thread details card and leave **Show used** off to display the remainder.
Keep the existing CLIProxy hub for per-account data.

After changing the service code, run
`systemctl --user restart t3-cliproxy-quota.service`.
