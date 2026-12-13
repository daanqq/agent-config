import { createServer } from "node:http";
import {
  fetchSharedPoolQuota,
  nearestPoolWindowReset,
  type PoolQuota,
} from "../../pi/agent/extensions/cliproxy-quota/quota.ts";

const periods = { "5h": "session", "7d": "weekly", "30d": "monthly" } as const;

export function quotaSnapshot(pool: PoolQuota) {
  const windows = (Object.keys(periods) as Array<keyof typeof periods>).flatMap((id) => {
    const window = pool.windows[id];
    if (!window) return [];
    const reset = nearestPoolWindowReset(pool.accounts, id);
    const count = pool.accounts.filter((account) => account.windows[id]).length;
    const coverage = count === pool.totalAccounts ? "" : ` (${count}/${pool.totalAccounts})`;
    return [{
      id,
      kind: periods[id],
      label: `Codex ${id}${coverage}`,
      usedPercent: 100 - window.remaining,
      resetsAt: reset === undefined ? undefined : new Date(reset).toISOString(),
    }];
  });

  // T3 binds each HTTP account to a single provider instance.
  return {
    version: 1,
    accounts: ["pi", "pi_freehand"].map((providerInstanceId) => ({
      id: `codex-pool-${providerInstanceId}`,
      label: "CLIProxy Codex pool",
      providerInstanceId,
      windows,
    })),
  };
}

if (import.meta.main) {
  createServer(async (request, response) => {
    if (request.method !== "GET" || request.url !== "/quota") {
      response.writeHead(404).end();
      return;
    }
    try {
      const snapshot = quotaSnapshot(await fetchSharedPoolQuota());
      response.writeHead(200, { "Content-Type": "application/json", "Cache-Control": "no-store" });
      response.end(JSON.stringify(snapshot));
      console.log("Served pooled quota for Pi and Pi Freehand");
    } catch {
      // Upstream errors can include account names and raw management responses.
      console.error("Could not load CLIProxy quota");
      response.writeHead(503).end("CLIProxy quota unavailable");
    }
  }).listen(18743, "127.0.0.1");
}
