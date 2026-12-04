import assert from "node:assert/strict";
import test from "node:test";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import grepLiteralGlobExtension, {
  getGrepLiteralGlobBinaryPath,
} from "../grep-literal-glob.ts";

type ToolCallHandler = (event: {
  toolName: string;
  input: Record<string, unknown>;
}) => Promise<{ block?: boolean; reason?: string } | undefined>;

function loadHandler(): ToolCallHandler {
  let handler: ToolCallHandler | undefined;
  const api = {
    on(event: string, fn: ToolCallHandler) {
      if (event === "tool_call") handler = fn;
    },
  } as unknown as ExtensionAPI;
  grepLiteralGlobExtension(api);
  assert.ok(handler, "expected tool_call handler to be registered");
  return handler;
}

test("quotes unquoted grep --include glob in place for bash", async () => {
  const handler = loadHandler();
  const input: Record<string, unknown> = {
    command: "grep -rn --include=*.ts foo src/",
  };
  const res = await handler({ toolName: "bash", input });
  assert.equal(res, undefined);
  assert.equal(input.command, "grep -rn --include='*.ts' foo src/");
});

test("blocks check command piped into tail without pipefail for bash and bg_start", async () => {
  const handler = loadHandler();
  for (const toolName of ["bash", "bg_start"]) {
    const input: Record<string, unknown> = {
      command: "make check | tail -n 20",
    };
    const res = await handler({ toolName, input });
    assert.equal(res?.block, true, `expected block for ${toolName}`);
    assert.match(res?.reason ?? "", /run-check\.py/);
  }
});

test("ignores non-shell tools and passes through clean commands", async () => {
  const handler = loadHandler();
  const readInput: Record<string, unknown> = { command: "make check | tail -n 20" };
  assert.equal(await handler({ toolName: "read", input: readInput }), undefined);

  const okInput: Record<string, unknown> = { command: "git status -s" };
  assert.equal(await handler({ toolName: "bash", input: okInput }), undefined);
  assert.equal(okInput.command, "git status -s");
});

test("fails open when hook binary does not exist", async () => {
  const prev = process.env.PI_GREP_LITERAL_GLOB_BIN;
  process.env.PI_GREP_LITERAL_GLOB_BIN = "/nonexistent/grep-literal-glob";
  try {
    assert.equal(getGrepLiteralGlobBinaryPath(), "/nonexistent/grep-literal-glob");
    const handler = loadHandler();
    const input: Record<string, unknown> = { command: "make check | tail -n 20" };
    assert.equal(await handler({ toolName: "bash", input }), undefined);
  } finally {
    if (prev === undefined) delete process.env.PI_GREP_LITERAL_GLOB_BIN;
    else process.env.PI_GREP_LITERAL_GLOB_BIN = prev;
  }
});
