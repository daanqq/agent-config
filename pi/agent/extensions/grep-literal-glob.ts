import { spawn } from "node:child_process";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

const GUARDED_TOOLS = new Set(["bash", "bg_start"]);
const HOOK_TIMEOUT_MS = 5_000;

export interface GuardDecision {
  decision?: "allow" | "deny";
  reason?: string;
  overwrite?: { CommandLine?: string };
}

export function getGrepLiteralGlobBinaryPath(): string {
  return (
    process.env.PI_GREP_LITERAL_GLOB_BIN ??
    join(homedir(), ".local", "libexec", "agent-config", "grep-literal-glob")
  );
}

export function runGrepLiteralGlob(
  command: string,
  binaryPath: string = getGrepLiteralGlobBinaryPath(),
): Promise<GuardDecision | undefined> {
  return new Promise((resolve) => {
    let settled = false;
    const finish = (value: GuardDecision | undefined) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(value);
    };

    let child: ReturnType<typeof spawn>;
    try {
      child = spawn(binaryPath, [], { stdio: ["pipe", "pipe", "ignore"] });
    } catch {
      finish(undefined);
      return;
    }

    const timer = setTimeout(() => {
      child.kill("SIGKILL");
      finish(undefined);
    }, HOOK_TIMEOUT_MS);

    let stdout = "";
    child.stdout?.setEncoding("utf8");
    child.stdout?.on("data", (chunk: string) => {
      stdout += chunk;
    });

    child.on("error", () => finish(undefined));
    child.on("close", (code) => {
      if (code !== 0 || !stdout.trim()) {
        finish(undefined);
        return;
      }
      try {
        finish(JSON.parse(stdout) as GuardDecision);
      } catch {
        finish(undefined);
      }
    });

    // Reuse the Antigravity JSON protocol: it always returns structured allow/deny/overwrite JSON on stdout.
    const payload = JSON.stringify({
      hookEventName: "PreToolUse",
      toolCall: {
        name: "run_command",
        args: { CommandLine: command },
      },
    });

    child.stdin?.on("error", () => {});
    child.stdin?.end(payload);
  });
}

export default function (pi: ExtensionAPI) {
  pi.on("tool_call", async (event) => {
    if (!GUARDED_TOOLS.has(event.toolName)) return;
    const input = event.input as Record<string, unknown> | undefined;
    if (!input || typeof input.command !== "string" || !input.command) return;

    const result = await runGrepLiteralGlob(input.command);
    if (!result) return;

    if (result.decision === "deny") {
      return {
        block: true,
        reason: result.reason || "Command blocked by grep-literal-glob.",
      };
    }

    if (
      result.decision === "allow" &&
      typeof result.overwrite?.CommandLine === "string"
    ) {
      input.command = result.overwrite.CommandLine;
    }
  });
}
