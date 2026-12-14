import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]
SOURCE = ROOT / "common/hooks/grep-literal-glob.go"
HOOK_COMMAND = '"$HOME/.local/libexec/agent-config/grep-literal-glob"'


class GrepLiteralGlobHookTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temporary = tempfile.TemporaryDirectory(prefix="grep-hook-test-")
        cls.addClassCleanup(temporary.cleanup)
        cls.hook = Path(temporary.name) / "grep-literal-glob"
        cls.build_env = {**os.environ, "CGO_ENABLED": "0", "GOTOOLCHAIN": "local",
                         "GOPROXY": "off", "GOSUMDB": "off"}
        subprocess.run(["go", "build", "-trimpath", "-o", str(cls.hook), str(SOURCE)],
                       env=cls.build_env, check=True, capture_output=True, text=True, timeout=120)

    def invoke(self, command=None, **overrides):
        payload = {"hook_event_name": "PreToolUse", "tool_name": "Bash",
                   "tool_input": {"command": command}, "cwd": "/nonexistent"}
        payload.update(overrides)
        return subprocess.run([str(self.hook)], input=json.dumps(payload),
                              text=True, capture_output=True, timeout=5)

    def check_commands(self, commands, blocked):
        for command in commands:
            with self.subTest(command=command):
                result = self.invoke(command)
                self.assertEqual(result.returncode, 2 if blocked else 0, result.stderr)
                self.assertEqual(result.stdout, "")
                if blocked:
                    self.assertIn("Quote", result.stderr)
                    self.assertIn("rg -g", result.stderr)
                else:
                    self.assertEqual(result.stderr, "")

    def test_literal_option_globs_are_quoted(self):
        for command, expected in [
            ("grep -R --include=*.json foo .", "grep -R --include='*.json' foo ."),
            ("grep --exclude *.md foo .", "grep --exclude '*.md' foo ."),
            ("grep --include=foo?.tsx foo .", "grep --include='foo?.tsx' foo ."),
            ("grep --include=файл?.tsx foo .", "grep --include='файл?.tsx' foo ."),
            ("grep --include=😀*.json foo .", "grep --include='😀*.json' foo ."),
            ("grep --exclude=[ab].txt foo .", "grep --exclude='[ab].txt' foo ."),
            ("cd /tmp && grep --include=*.tsx foo . | head; true",
             "cd /tmp && grep --include='*.tsx' foo . | head; true"),
            ("echo ok; /usr/bin/grep --exclude=*.md foo .", "echo ok; /usr/bin/grep --exclude='*.md' foo ."),
            ("grep \\\n --include=*.json foo .", "grep \\\n --include='*.json' foo ."),
            ("grep --include=*.json foo . # comment", "grep --include='*.json' foo . # comment"),
            ("grep --include foo#?.md foo .", "grep --include 'foo#?.md' foo ."),
            ("grep --include=*.md foo <<'EOF'\ntext\nEOF\n", "grep --include='*.md' foo <<'EOF'\ntext\nEOF\n"),
            ("cat <<EOF\nignored\nEOF\ngrep --include=*.md foo .", "cat <<EOF\nignored\nEOF\ngrep --include='*.md' foo ."),
            ("cat <<A <<B\nignored\nA\nignored\nB\ngrep --include=*.json x",
             "cat <<A <<B\nignored\nA\nignored\nB\ngrep --include='*.json' x"),
            ("grep -rn --include=*.ts --include=*.tsx --exclude-dir=node_modules foo src",
             "grep -rn --include='*.ts' --include='*.tsx' --exclude-dir=node_modules foo src"),
        ]:
            self.assert_quoted(command, expected)

    def assert_quoted(self, command, expected):
        with self.subTest(command=command):
            result = self.invoke(command, tool_input={"command": command, "description": "d", "timeout": 5})
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stderr, "")
            output = json.loads(result.stdout)["hookSpecificOutput"]
            self.assertEqual(output["hookEventName"], "PreToolUse")
            self.assertNotIn("permissionDecision", output)
            self.assertEqual(output["updatedInput"], {"command": expected, "description": "d", "timeout": 5})
            self.assertIn("single-quoted", output["additionalContext"])

    def test_partly_quoted_option_globs_block(self):
        self.check_commands([
            r"grep --include=\ud800*.json foo .",
            "grep --include='prefix'*.json foo .",
            "grep '--include='*.json foo .",
            "grep --exclude=\\**.md foo .",
            "grep --include=*.md --include='a'*.ts foo .",
        ], True)
        result = self.invoke("npm test | grep --include=*.ts x")
        self.assertEqual(result.returncode, 2)
        self.assertIn("run-check.py", result.stderr)

    def test_quotes_and_escapes_allow(self):
        self.check_commands([
            "grep --include='*.json' foo .",
            "grep --include='файл?.json' foo .",
            'grep --exclude "*.md" foo .',
            "grep '--include=*.json' foo .",
            "grep --include=\\*.json foo .",
            "grep --exclude=foo\\?.md foo .",
            "grep --include=\\[ab\\].txt foo .",
            "grep --include='['ab']'.txt foo .",
            "grep --include=\\*'?.json' foo .",
            "grep --include='a'\\*.json foo .",
            'grep --include="a\\\"*.json" foo .',
            'grep --include="a\\\\*.json" foo .',
            "grep --include='a\n*.json' foo .",
        ], False)

    def test_mentions_and_unrelated_globs_allow(self):
        self.check_commands([
            "echo grep --include=*.json",
            "printf '%s' 'grep --include=*.json'",
            'python3 -c "print(\'grep --include=*.json\')"',
            "python3 -c 'print(\"grep --include=*.json\")'",
            "# grep --include=*.json\necho ok",
            "echo ok # grep --include=*.json",
            "grep pattern *.json",
            "rg -g *.json foo",
            "grep --include=plain.json foo .",
            "grep --include=[abc foo .",
            "grep -- --include=*.json",
            "grep -e --include=*.json .",
            "grep --regexp --exclude=*.md .",
            "grep --file --include=*.json .",
            "grep -ne --include=*.json .",
            "grep foo > --include=*.json",
            "grep foo <<< 'grep --include=*.json'",
        ], False)

    def test_heredocs_are_opaque(self):
        self.check_commands([
            "python3 <<'PY'\ngrep --include=*.json\nPY\n",
            "cat <<EOF\ngrep --include=*.json\n$(grep --exclude=*.md)\nEOF\n",
            'cat <<"EOF" # header\ngrep --include=*.json\nEOF\n',
            "cat <<\\EOF\ngrep --include=*.json\nEOF\n",
            "cat <<'КОНЕЦ'\ngrep --include=*.json\nКОНЕЦ\n",
            "cat <<-EOF\n\tgrep --include=*.json\n\tEOF\n",
            "cat <<A <<'B'\ngrep --include=*.json\nA\ngrep --exclude=*.md\nB\n",
        ], False)
        self.assert_quoted("cat <<A <<B\nignored\nA\nignored\nB\ngrep --include=*.json x",
                           "cat <<A <<B\nignored\nA\nignored\nB\ngrep --include='*.json' x")

    def test_unsupported_or_dynamic_input_fails_open(self):
        self.check_commands([
            "grep --include=$PATTERN*.md x",
            "grep --include=${PATTERN}*.md x",
            "echo $(grep --include=*.md x)",
            "echo `grep --include=*.md x`",
            "(grep --include=*.md x)",
            "sh -c 'grep --include=*.md x'",
            "env LC_ALL=C grep --include=*.md x",
            "grep --include='*.md x",
            "cat <<EOF\ngrep --include=*.md x\n",
        ], False)

    def check_pipes(self, commands, blocked):
        for command in commands:
            with self.subTest(command=command):
                result = self.invoke(command)
                self.assertEqual(result.returncode, 2 if blocked else 0, result.stderr)
                self.assertEqual(result.stdout, "")
                if blocked:
                    self.assertIn("$HOME/.local/bin/run-check.py", result.stderr)
                    self.assertIn("not executed or rewritten", result.stderr)
                else:
                    self.assertEqual(result.stderr, "")

    def test_check_output_piped_into_filters_blocks(self):
        self.check_pipes([
            "npm run test:run 2>&1 | grep -E 'Test Files|Tests |FAIL' | head",
            'n exec "$(cat .nvmrc)" npm run test:run 2>&1 | grep -E "Tests"',
            'cd tidy-client && n exec "$(cat "$(pwd)/.nvmrc")" npm run typecheck | head -20',
            "cd tidy-client && npx tsc --noEmit -p . | head -20",
            "npx eslint src | rg error",
            "CI=1 npm test | head",
            "timeout -k 5 300 npx vitest run | grep FAIL",
            "pnpm lint | grep warn",
            "npm run -s typecheck:client 2>&1 | head -5",
            "./node_modules/.bin/vitest run x | grep -v skip",
            "npm run check:quick | egrep x",
            "echo start\nnpm test 2>&1 | /usr/bin/grep -c passed",
            "mise exec -- npm run test:run 2>&1 | grep -E Tests",
            "cd tidy-client && mise x node@24 -- npx tsc --noEmit | head -20",
            "npm run check 2>&1 | rg '^# (pass|fail)'; set -o pipefail; rg -n token . | head",
            "npm test | grep x && set -euo pipefail",
            "mise exec -- yarn tsc --noEmit -p . 2>&1 | grep -c 'error TS'",
            "mise exec -- yarn ts-check --affected 2>&1 | grep error",
            "yarn type-check | head",
            "pnpm exec eslint src | rg error",
            "npm exec vitest run | grep FAIL",
            "bun x jest | head",
            "PYTHONPATH=. python3 -m unittest tests.test_quota_router 2>&1 | grep -E '^(FAIL|ERROR):'",
            "python -m unittest discover -s tests | head -20",
            "timeout 60 python3 -B -m unittest -q | rg FAIL",
            "npm test 2>&1 | grep passing; npm run build 2>&1 | tail -2; echo build=${PIPESTATUS[0]}",
            'npm test | grep x; true; echo "${PIPESTATUS[0]}"',
            "npm test | grep x && echo ok",
            "bash test/allocation.test.sh 2>&1 | grep -E 'pass|FAIL'",
            "sh -x tests/run.sh | head",
            "./scripts/run-tests.sh | rg FAIL",
            "npm run test:run 2>&1 | tail -40",
            "mise exec -- npm run test:run 2>&1 | tail -40",
            "cd tidy-client && mise exec -- npm run lint -- --quiet && TZ=UTC mise exec -- npm run test:coverage -- --no-cache | tail -n 30",
            "yarn ts-check --affected 2>&1 | tail -6",
            "python3 -m unittest discover -s tests 2>&1 | tail -5",
            "bash test/allocation.test.sh 2>&1 | tail -5",
        ], True)

    def test_check_output_kept_or_unrelated_pipes_allow(self):
        self.check_pipes([
            "set -o pipefail; npm run test:run 2>&1 | tail -40",
            "set -o pipefail; npm run test:run | grep FAIL",
            "cd x && set -euo pipefail && npm test | rg x",
            "npm run test:run | tee log; echo ${PIPESTATUS[0]}",
            "npm run test:run > log 2>&1; grep Errors log",
            "grep vitest package.json | head",
            "npm ci | head",
            "npm run build | grep error",
            "echo npm run test | grep x",
            "git log --oneline | head",
            'python3 run-check.py --tail 40 -- n exec "$(cat .nvmrc)" npm run test:run',
            'sh -c "npm test | grep x"',
            "npm test",
            "mise exec node@24 npm test | grep x",
            "yarn add -D vitest | tail -3",
            "pnpm exec prettier --check . | head",
            "npx oxlint --rules | grep no-unused",
            "npx eslint --help | grep -- --fix",
            "mise exec -- npx tsc --version | head -1",
            "npx vitest --help | rg shuffle",
            "set -o pipefail; python3 -m unittest discover -s tests 2>&1 | tail -5",
            "set -o pipefail; python3 -m unittest | grep FAIL",
            "python3 -m json.tool data.json | head",
            "python3 script.py -m unittest | grep x",
            "python3 -m unittest --help | grep discover",
            "npm test 2>&1 | grep passing; echo test=${PIPESTATUS[0]}",
            'npm test | grep x | head\necho "${PIPESTATUS[@]}"',
            "set -o pipefail; bash test/allocation.test.sh 2>&1 | tail -5",
            "bash scripts/build.sh | grep error",
            "bash latest.sh | grep x",
        ], False)

    def test_rm_over_shared_run_check_logs(self):
        for command, blocked in [
            ("npx vitest run x; rm -rf /tmp/run-check-* /tmp/mr2770-s.txt 2>/dev/null; ls /tmp", True),
            ("rm -rf /tmp/run-check-*/", True),
            ('rm -r "$TMPDIR"/run-check-?*', True),
            ("rm -rf /tmp/run-check-w_aze9r0", False),
            ("rm -rf '/tmp/run-check-*'", False),
            ("ls /tmp/run-check-* | head", False),
            ("rm -rf /tmp/mr2770-*", False),
        ]:
            with self.subTest(command=command):
                result = self.invoke(command)
                self.assertEqual(result.returncode, 2 if blocked else 0, result.stderr)
                if blocked:
                    self.assertIn("other sessions", result.stderr)
                    self.assertIn("not executed or rewritten", result.stderr)
                else:
                    self.assertEqual(result.stderr, "")

    def test_worktree_prune_without_dry_run(self):
        for command, blocked in [
            ("git worktree remove --force /tmp/t && git worktree prune && git worktree list", True),
            ("git -C /home/user/echat/tidy-client worktree prune -v", True),
            ("GIT_TRACE=1 git --no-pager worktree prune --expire now", True),
            ("cd repo; /usr/bin/git worktree prune", True),
            ("git worktree prune --dry-run", False),
            ("git -C repo worktree prune -n -v", False),
            ("git worktree remove /tmp/t", False),
            ("git worktree list | grep prune", False),
            ("echo git worktree prune", False),
            ("git commit -m 'worktree prune'", False),
        ]:
            with self.subTest(command=command):
                result = self.invoke(command)
                self.assertEqual(result.returncode, 2 if blocked else 0, result.stderr)
                if blocked:
                    self.assertIn("git worktree remove <path>", result.stderr)
                    self.assertIn("not executed or rewritten", result.stderr)
                else:
                    self.assertEqual(result.stderr, "")

    def test_quoted_substitutions_are_opaque_words(self):
        for command, expected in [
            ('grep --include=*.json "$(pwd)" .', 'grep --include=\'*.json\' "$(pwd)" .'),
            ('grep --include=*.json "${HOME}/x" .', 'grep --include=\'*.json\' "${HOME}/x" .'),
            ('grep "$(echo 😀)" --include=*.json .', 'grep "$(echo 😀)" --include=\'*.json\' .'),
        ]:
            self.assert_quoted(command, expected)
        self.check_commands([
            'echo "$(grep --include=*.md x)"',
            'echo "$(unbalanced"',
            'echo "$(echo `date`)" && grep --include=*.md x',
        ], False)

    def test_assignment_substitutions_are_opaque_words(self):
        self.check_pipes([
            'cd tidy-client-T-3594; V=$(cat .nvmrc); n exec $V npx vitest run tests/unit/MessagesNew.test.ts 2>&1 | grep -E "×|Tests |FAIL|Error" | head -20',
            'cd tidy-client-T-3594; export N_PREFIX=$HOME/.n; V=$(cat .nvmrc); n exec $V npx vitest run tests/unit/MessagesNew.test.ts 2>&1 | grep -E "×|Tests "',
            'cd tidy-client-T-3594; export N_PREFIX=$HOME/.n; V=$(cat .nvmrc); n exec $V npm run typecheck:test 2>&1 | grep -c "error TS"',
            'V=${NODE_VERSION}; n exec $V npm test | head',
            'V=$(cat .nvmrc); n exec $V npm run test:run 2>&1 | tail -40',
        ], True)
        self.check_pipes([
            'set -o pipefail; V=$(cat .nvmrc); n exec $V npm run test:run 2>&1 | tail -40',
            'echo $(cat .nvmrc) | grep 24',
            '"V"=$(cat .nvmrc); npm test | grep x',
            'npm test $(cat args) | grep x',
        ], False)

    def test_hook_input_boundary(self):
        for overrides in ({"tool_name": "Read"}, {"hook_event_name": "PostToolUse"},
                          {"tool_input": None}, {"tool_input": []},
                          {"tool_input": {"command": 12}}):
            with self.subTest(overrides=overrides):
                result = self.invoke("grep --include=*.md x", **overrides)
                self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""))
        for payload in ("not json", "[]", "null", "{}", "{} {}",
                        '{"HOOK_EVENT_NAME":"PreToolUse","tool_name":"Bash",'
                        '"tool_input":{"command":"grep --include=*.md x"}}'):
            result = subprocess.run([str(self.hook)], input=payload,
                                    text=True, capture_output=True, timeout=5)
            self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""))

    def test_lone_surrogates_cannot_close_heredocs_early(self):
        self.check_commands([
            "cat <<'\ud800'\n\ufffd\ngrep --include=*.json x .\n\ud800\n",
            "cat <<'\ufffd'\n\ud800\ngrep --include=*.json x .\n\ufffd\n",
            "grep --include=\ud800*.json x .",
            "grep --include=\udc00*.json x .",
        ], False)

    def test_commands_are_never_executed(self):
        with tempfile.TemporaryDirectory() as directory:
            target = Path(directory) / "must-not-exist"
            for command in (f"touch {target}; grep --include=*.md x",
                            f"touch {target}; grep --include='*.md' x"):
                self.invoke(command)
                self.assertFalse(target.exists())

    def test_settings_use_compiled_hook(self):
        for rel in ("antigravity/hooks.json", "antigravity/t3-hooks.json"):
            ag_hooks = json.loads((ROOT / rel).read_text())
            ag_handlers = [handler for entry in ag_hooks.values()
                           for group in entry.get("PreToolUse", [])
                           if group.get("matcher") == "^run_command$"
                           for handler in group.get("hooks", [])]
            self.assertEqual(sum(handler.get("command") == HOOK_COMMAND for handler in ag_handlers), 1, rel)
        t3_hooks = json.loads((ROOT / "antigravity/t3-hooks.json").read_text())
        mcp_handlers = [handler for entry in t3_hooks.values()
                        for group in entry.get("PreToolUse", [])
                        if group.get("matcher") == "^call_mcp_tool$"
                        for handler in group.get("hooks", [])]
        self.assertEqual(sum(handler.get("command") == HOOK_COMMAND for handler in mcp_handlers), 1)

    def test_antigravity_delegate_task_validation(self):
        def invoke_mcp(server_name, tool_name, arguments):
            payload = {
                "hookEventName": "PreToolUse",
                "toolCall": {
                    "id": "toolu_mcp_1",
                    "name": "call_mcp_tool",
                    "args": {
                        "ServerName": server_name,
                        "ToolName": tool_name,
                        "Arguments": arguments,
                    },
                },
                "cwd": "/nonexistent",
            }
            return subprocess.run([str(self.hook)], input=json.dumps(payload),
                                  text=True, capture_output=True, timeout=5)

        canonical = '{"providerInstanceId":"acpRegistry_deepseek_harness","model":"[\\"opencode-go\\",\\"deepseek-v4.1-flash\\"]","options":{"reasoning_effort":"high"}}'

        for label, arguments in [
            ("target array with null", {"task": "Inspect auth flow", "target": [None]}),
            ("target null", {"task": "Inspect auth flow", "target": None}),
            ("target number", {"task": "Inspect auth flow", "target": 42}),
            ("target bool", {"task": "Inspect auth flow", "target": True}),
            ("target empty object", {"task": "Inspect auth flow", "target": {}}),
            ("target empty provider", {"task": "Inspect auth flow", "target": {"providerInstanceId": "  ", "model": "m"}}),
            ("target non-string model", {"task": "Inspect auth flow", "target": {"providerInstanceId": "p", "model": ["a", "b"]}}),
            ("target invalid json string", {"task": "Inspect auth flow", "target": "{bad json"}),
            ("target json string null", {"task": "Inspect auth flow", "target": "null"}),
            ("target json string array", {"task": "Inspect auth flow", "target": "[null]"}),
            ("empty task", {"task": "   ", "target": {"providerInstanceId": "p", "model": "m"}}),
            ("missing task", {"target": {"providerInstanceId": "p", "model": "m"}}),
            ("placeholder task", {"task": "placeholder", "target": {"providerInstanceId": "p", "model": "m"}}),
            ("dummy task", {"task": "dummy"}),
            ("todo task", {"task": "TODO"}),
            ("ellipsis task", {"task": "..."}),
        ]:
            with self.subTest(denied=label):
                res = invoke_mcp("t3-code", "delegate_task", arguments)
                self.assertEqual(res.returncode, 0, res.stderr)
                out = json.loads(res.stdout)
                self.assertEqual(out["decision"], "deny")
                self.assertIn(canonical, out["reason"])

        for label, server, tool, arguments in [
            ("valid object target", "t3-code", "delegate_task", {
                "task": "Inspect auth flow",
                "target": {
                    "providerInstanceId": "acpRegistry_deepseek_harness",
                    "model": '["opencode-go","deepseek-v4.1-flash"]',
                    "options": {"reasoning_effort": "high"},
                },
            }),
            ("valid json string target", "t3-code", "delegate_task", {
                "task": "Inspect auth flow",
                "target": canonical,
            }),
            ("valid omitted target", "t3-code", "delegate_task", {
                "task": "Inspect auth flow",
            }),
            ("valid provider only", "t3-code", "delegate_task", {
                "task": "Inspect auth flow",
                "target": {"providerInstanceId": "acpRegistry_deepseek_harness"},
            }),
            ("valid model only", "t3-code", "delegate_task", {
                "task": "Inspect auth flow",
                "target": {"model": "gemini-4-neon"},
            }),
            ("other t3-code tool", "t3-code", "orchestrator_capabilities", {}),
            ("other server", "sph-issues", "delegate_task", {"task": "", "target": None}),
            ("unknown arguments shape fail-open", "t3-code", "delegate_task", None),
        ]:
            with self.subTest(allowed=label):
                res = invoke_mcp(server, tool, arguments)
                self.assertEqual(res.returncode, 0, res.stderr)
                self.assertEqual(json.loads(res.stdout), {"decision": "allow"})

    def test_antigravity_pretooluse_contract(self):
        def invoke_ag(command, tool_name="run_command", extra_args=None):
            args = {"CommandLine": command}
            if extra_args:
                args.update(extra_args)
            payload = {
                "hookEventName": "PreToolUse",
                "toolCall": {"id": "toolu_1", "name": tool_name, "args": args},
                "cwd": "/nonexistent",
            }
            return subprocess.run([str(self.hook)], input=json.dumps(payload),
                                  text=True, capture_output=True, timeout=5)

        denied = invoke_ag("cd repo && TZ=UTC mise exec -- npm run test:coverage -- --no-cache | tail -n 30")
        self.assertEqual(denied.returncode, 0, denied.stderr)
        self.assertEqual(denied.stderr, "")
        denied_out = json.loads(denied.stdout)
        self.assertEqual(denied_out["decision"], "deny")
        self.assertIn("tail", denied_out["reason"])
        self.assertNotIn("overwrite", denied_out)

        allowed_default = invoke_ag("set -o pipefail; TZ=UTC mise exec -- npm run test:coverage -- --no-cache | tail -n 30")
        self.assertEqual(allowed_default.returncode, 0, allowed_default.stderr)
        self.assertEqual(json.loads(allowed_default.stdout), {
            "decision": "allow",
            "overwrite": {"NotificationTimeoutSeconds": 180},
        })

        allowed_explicit = invoke_ag("echo ok", extra_args={"NotificationTimeoutSeconds": 60})
        self.assertEqual(allowed_explicit.returncode, 0, allowed_explicit.stderr)
        self.assertEqual(json.loads(allowed_explicit.stdout), {"decision": "allow"})

        allowed_explicit_str = invoke_ag("echo ok", extra_args={"NotificationTimeoutSeconds": "45"})
        self.assertEqual(allowed_explicit_str.returncode, 0, allowed_explicit_str.stderr)
        self.assertEqual(json.loads(allowed_explicit_str.stdout), {"decision": "allow"})

        for zero_or_null in (0, -5, None):
            with self.subTest(timeout=zero_or_null):
                res = invoke_ag("echo ok", extra_args={"NotificationTimeoutSeconds": zero_or_null})
                self.assertEqual(res.returncode, 0, res.stderr)
                self.assertEqual(json.loads(res.stdout), {
                    "decision": "allow",
                    "overwrite": {"NotificationTimeoutSeconds": 180},
                })

        daemon = invoke_ag("npm run dev", extra_args={"IsDaemon": True})
        self.assertEqual(daemon.returncode, 0, daemon.stderr)
        self.assertEqual(json.loads(daemon.stdout), {"decision": "allow"})

        rewritten = invoke_ag("grep -R --include=*.json foo .")
        self.assertEqual(rewritten.returncode, 0, rewritten.stderr)
        self.assertEqual(json.loads(rewritten.stdout), {
            "decision": "allow",
            "overwrite": {
                "CommandLine": "grep -R --include='*.json' foo .",
                "NotificationTimeoutSeconds": 180,
            },
        })

        rewritten_explicit = invoke_ag(
            "grep -R --include=*.json foo .",
            extra_args={"NotificationTimeoutSeconds": 90},
        )
        self.assertEqual(rewritten_explicit.returncode, 0, rewritten_explicit.stderr)
        self.assertEqual(json.loads(rewritten_explicit.stdout), {
            "decision": "allow",
            "overwrite": {"CommandLine": "grep -R --include='*.json' foo ."},
        })

        other = invoke_ag("npm test | tail -n 5", tool_name="read_file")
        self.assertEqual(other.returncode, 0, other.stderr)
        self.assertEqual(json.loads(other.stdout), {"decision": "allow"})

    def test_install_builds_native_hook_and_preserves_it_on_build_failure(self):
        with tempfile.TemporaryDirectory(prefix="grep-install-test-") as directory:
            home = Path(directory) / "home with spaces"
            home.mkdir()
            env = {**self.build_env, "GOCACHE": os.environ.get(
                "GOCACHE", str(Path.home() / ".cache/go-build")), "HOME": str(home)}
            command = ["make", "install-hooks", f"HOME={home}"]
            result = subprocess.run(command, cwd=ROOT, env=env,
                                    capture_output=True, text=True, timeout=120)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            binary = home / ".local/libexec/agent-config/grep-literal-glob"
            self.assertTrue(os.access(binary, os.X_OK))
            before = binary.read_bytes()
            result = subprocess.run(HOOK_COMMAND, shell=True, env=env, input=json.dumps({
                "hook_event_name": "PreToolUse", "tool_name": "Bash",
                "tool_input": {"command": "grep --include='a'*.json x ."},
            }), capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 2, result.stderr)
            tools = Path(directory) / "tools"
            tools.mkdir()
            compiler = tools / "go"
            compiler.write_text("#!/bin/sh\necho 'fixture build failure' >&2\nexit 23\n")
            compiler.chmod(0o755)
            result = subprocess.run(command, cwd=ROOT,
                                    env={**env, "PATH": f"{tools}:{env['PATH']}"},
                                    capture_output=True, text=True, timeout=5)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("fixture build failure", result.stderr)
            self.assertEqual(binary.read_bytes(), before)
            self.assertEqual(list(binary.parent.glob(".*")), [])

    def test_blocks_make_check_targets_piped_to_head_or_tail(self):
        for cmd in (
            "cd ~/agent-config && make check 2>&1 | tail -n 50",
            "make -C ~/agent-config test | head -n 20",
        ):
            with self.subTest(cmd=cmd):
                result = self.invoke(cmd)
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("$HOME/.local/bin/run-check.py", result.stderr)
        allowed = self.invoke("make plan | head -n 20")
        self.assertEqual(allowed.returncode, 0, allowed.stderr)

    def test_blocks_broken_python_inline_fstring_backslash_quotes(self):
        blocked_commands = [
            r"""python3 -c 'print(f"=== {m[\"id\"]} ===")'""",
            r"""python3 -c 'print(f"Total: {data[\"row_count\"]}")'""",
            r"""python -u -B -c 'print(f"Total: {data[\"row_count\"]}")'""",
            r"""PYTHONPATH=. env LC_ALL=C python3.12 -E -s -c 'print(rf"=== {m[\"id\"]} ===")'""",
            r"""cd repo && python3 -c 'print(F"val={d[\"k\"]:>10}")'""",
            r"""python3 -c 'print(f"{\"\\n\".join(xs)}")'""",
            "python3 -c 'print(f\"\"\"=== {m[\\\"id\\\"]} ===\"\"\")'",
        ]
        for command in blocked_commands:
            with self.subTest(blocked=command):
                result = self.invoke(command)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn("python3 - <<'PY'", result.stderr)
                self.assertIn("not executed or rewritten", result.stderr)

        allowed_commands = [
            "python3 - <<'PY'\nprint(f\"=== {m['id']} ===\")\nPY\n",
            "python3 -c 'print(\"ok\")'",
            'python3 -c \'import json; print(json.dumps({"a": 1}))\'',
            'python3 -c "print(\\"hi\\")"',
            r"""python3 -c 'print(f"{d['\''k'\'']}")'""",
            'python3 -c "print(f\\"{d[\'k\']}\\")"',
            r"""python3 -c 'print(f"{a} \"quoted\"")'""",
            r"""python3 -c 'print(f"{{\"a\": \"b\"}}")'""",
            r"""python3 -c 'print(f"{x:\"}")'""",
            r"""echo 'python3 -c f"=== {m[\"id\"]} ==="'""",
        ]
        for command in allowed_commands:
            with self.subTest(allowed=command):
                result = self.invoke(command)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stderr, "")

        ag_payload = {
            "hookEventName": "PreToolUse",
            "toolCall": {
                "id": "toolu_py_1",
                "name": "run_command",
                "args": {"CommandLine": r"""python3 -c 'print(f"=== {m[\"id\"]} ===")'"""},
            },
            "cwd": "/nonexistent",
        }
        ag_res = subprocess.run([str(self.hook)], input=json.dumps(ag_payload),
                                text=True, capture_output=True, timeout=5)
        self.assertEqual(ag_res.returncode, 0, ag_res.stderr)
        ag_out = json.loads(ag_res.stdout)
        self.assertEqual(ag_out["decision"], "deny")
        self.assertIn("python3 - <<'PY'", ag_out["reason"])


if __name__ == "__main__":
    unittest.main()
