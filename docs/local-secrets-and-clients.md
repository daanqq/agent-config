# Local secrets and client notes

## Local data and credentials

The repository does not import authentication files, secrets, sessions, plugin
caches, history, or old repositories' `.git` directories. Pi's checkout-specific
`.pi/settings.json` is excluded; package declarations stay in client settings
while their installers own runtime state.

## CLIProxyAPI and Tailscale

On another machine, copy `pi/agent/models.example.json` to `~/.pi/agent/models.json`
and set `CLIPROXY_API_KEY` privately. Pi sends that key to CLIProxyAPI in
`X-Api-Key`; the `apiKey` field holds a public placeholder from which Pi's Codex
client reads the account ID. The installer does not perform this copy.

Pi and Codex use CLIProxyAPI through Tailscale at
`https://new.tail354056.ts.net`; connect Tailscale with MagicDNS enabled before
starting them. The SSH tunnel to `http://127.0.0.1:8317` was removed because its
long-lived connection stalled requests for up to 20 seconds, while Tailscale to
the same server stayed stable. Existing private `~/.pi/agent/models.json` files
must be updated separately; changing the example does not update them.

## Client skill layout and Codex policy

- Shared skills live in `common/skills/` and are linked into `~/.agents/skills/`
  plus client directories via repository-relative symlinks.
- `mr-echat` remains a Pi extension; the portable skill lives in `antigravity/skills`
  and is explicitly linked into `~/.agents/skills` alongside `task-to-mr` and
  `review-auto`, so Codex can run them too.
- Codex has its own global instructions (`~/.codex/AGENTS.md` -> `codex/AGENTS.md`)
  and discovers shared skills through `~/.agents/skills`. Because Codex ignores
  `disable-model-invocation`, such skills also carry `agents/openai.yaml` with
  `allow_implicit_invocation: false` (checked by `tests/test_codex_skill_policy.py`).
  `~/.codex/config.toml` stays local and is seeded once from `codex/config.base.toml`
  by `make bootstrap`.
- In Antigravity ACP, due to open bug `pingdotgg/t3code#39324` (verified on
  `v0.1.14-nightly.20261128.5372`), neither `$skill` nor programmatic `/skill`
  through ACP injects the body of a skill with `disable-model-invocation: true`.
  For manual invocation use `/` in the T3 Code UI; in automation prompts
  (`agent-automations`), always include an explicit path to `SKILL.md` as a
  fallback (see `agent-retro/prompts.ts`).

## DeepSeek Harness (`dsh`) and `dsh-acp-mux`

- `links.json` links `~/.dsh/AGENTS.md` -> `pi/agent/AGENTS.md` and
  `t3/dsh-llm-concurrency/` into `~/.dsh/plugins/llm-concurrency`; `dsh`
  already discovers `~/.agents/skills/` natively. Runtime state and secrets
  (`~/.dsh/.credentials.yaml`, `~/.dsh/cordis.patch.yml`, sessions) stay local.
- `t3/dsh-llm-concurrency/index.mjs` is a zero-dependency Cordis plugin that
  gates `llm/stream` calls per provider inside the shared `dsh` daemon (max
  in-flight cap, start pacing, and shared cooldown on `RATE_LIMIT`), pairing
  with `retryPolicy` on the `opencode-go` provider in `~/.dsh/cordis.patch.yml`.
- `t3/dsh-acp-mux/` is a zero-dependency Go stdlib ACP multiplexer so multiple
  T3 Code threads share one detached `dsh --profile acp` daemon (spawned via
  `systemd-run --user` outside T3 Code's per-thread `AgentScope` cgroup, with
  `Setsid` fallback). Build offline and point T3 Code's Local ACP `Executable`
  at `~/.local/bin/dsh-acp-mux` (keeping `--profile` and `acp` arguments):

  ```bash
  (cd t3/dsh-acp-mux && CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
    go build -trimpath -o ~/.local/bin/dsh-acp-mux ./cmd/dsh-acp-mux)
  ```

  Inspect or stop the shared daemon with `dsh-acp-mux --status` / `dsh-acp-mux --stop`
  (it also exits automatically after `--idle-timeout`, default `10m`).

## T3 Code runtime and ACP sessions

- Editing `providerInstances` in `~/.t3/userdata/settings.json` reconfigures the
  provider live and immediately drops all active ACP sessions on it; make such
  edits only when that provider has 0 active threads.
- Start long-lived local dev servers (`bun run dev`, `vite`, etc.) via
  `run_command` with `IsDaemon: true` (or `systemd-run --user`), so ACP idle
  unload or restart between turns does not terminate them.
