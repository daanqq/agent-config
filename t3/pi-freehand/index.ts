import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import freehand from "pi-freehand/src/freehand.ts";
import {
  defaultFreeHandSettings,
  localFreeHandBranch,
  restoreFreeHandSettings,
} from "pi-freehand/src/freehand-settings.ts";

export default function (pi: ExtensionAPI) {
  // The T3 launch arguments filter file tools. FreeHand's own bash-only filter would drop MCP.
  defaultFreeHandSettings.bash = false;
  defaultFreeHandSettings.compaction = false;
  freehand(pi);

  // Let Pi recover from overflow even when the model has not trimmed its context in time.
  pi.on("session_before_compact", ({ reason }, ctx) => {
    if (reason !== "threshold") return;
    if (restoreFreeHandSettings(localFreeHandBranch(ctx.sessionManager)).enabled) return { cancel: true };
  });

  pi.on("before_agent_start", ({ systemPromptOptions: options }) => {
    if (!options.forceSystemPrompt) return;
    // Keep Pi's MCP and T3 sections. FreeHand already puts skills and project files in editable context.
    options.customPrompt = options.forceSystemPrompt;
    delete options.forceSystemPrompt;
    options.contextFiles = [];
    options.skills = [];
  });

  pi.on("before_provider_request", ({ payload }, { model }) => {
    if (model?.api !== "openai-codex-responses") return;
    if (!payload || typeof payload !== "object") return;
    const tools: unknown[] = "tools" in payload && Array.isArray(payload.tools) ? payload.tools : [];
    return { ...payload, tools: [...tools, { type: "web_search", external_web_access: true }] };
  });
}
