import assert from "node:assert/strict";
import test from "node:test";
import { apply, createProviderGate, normalizeConfig } from "./index.mjs";

function createFakeClock(start = 1000) {
	let current = start;
	let nextId = 1;
	const timers = new Map();

	return {
		clock: {
			now: () => current,
			setTimeout: (fn, delay) => {
				const id = nextId++;
				timers.set(id, { at: current + Math.max(0, delay), fn });
				return id;
			},
			clearTimeout: (id) => {
				timers.delete(id);
			},
		},
		get now() {
			return current;
		},
		get pendingTimers() {
			return timers.size;
		},
		advance(ms) {
			const target = current + ms;
			while (true) {
				let earliestId = null;
				let earliest = null;
				for (const [id, entry] of timers.entries()) {
					if (entry.at <= target && (earliest === null || entry.at < earliest.at)) {
						earliest = entry;
						earliestId = id;
					}
				}
				if (earliest === null) break;
				timers.delete(earliestId);
				current = earliest.at;
				earliest.fn();
			}
			current = target;
		},
	};
}

function createMockCtx(sharedLlm = {}) {
	const listeners = [];
	const cleanups = [];
	return {
		llm: sharedLlm,
		on(event, fn) {
			assert.equal(event, "llm/stream");
			listeners.push(fn);
			return () => {
				const idx = listeners.indexOf(fn);
				if (idx !== -1) listeners.splice(idx, 1);
			};
		},
		effect(fn) {
			const cleanup = fn();
			if (typeof cleanup === "function") cleanups.push(cleanup);
		},
		captureListener() {
			assert.equal(listeners.length, 1);
			return listeners[0];
		},
		stream(options, next) {
			assert.equal(listeners.length, 1);
			return listeners[0](options, next);
		},
		dispose() {
			for (const fn of cleanups.splice(0)) fn();
		},
	};
}

test("normalizeConfig validates keys and defaults", () => {
	const cfg = normalizeConfig({ providers: ["opencode-go"] });
	assert.deepEqual([...cfg.providers], ["opencode-go"]);
	assert.equal(cfg.maxConcurrent, 5);
	assert.equal(cfg.minStartIntervalMs, 250);
	assert.equal(cfg.rateLimitCooldownMs, 2000);
	assert.equal(cfg.maxCooldownMs, 15000);

	assert.throws(() => normalizeConfig({ unknownKey: 1 }), /unknown config key/);
	assert.throws(() => normalizeConfig({ maxConcurrent: 0 }), /positive integer/);
	assert.throws(() => normalizeConfig({ providers: [] }), /non-empty array/);
	assert.throws(() => normalizeConfig({ minStartIntervalMs: -1 }), /non-negative finite/);
});

test("limits concurrent in-flight streams per provider and releases on completion", async () => {
	const fake = createFakeClock();
	const ctx = createMockCtx();
	apply(
		ctx,
		{
			providers: ["opencode-go"],
			maxConcurrent: 2,
			minStartIntervalMs: 0,
		},
		{ clock: fake.clock },
	);

	let active = 0;
	let peak = 0;
	const gates = Array.from({ length: 4 }, () => Promise.withResolvers());
	const started = [];

	async function run(idx) {
		const chunks = [];
		const stream = ctx.stream({ provider: "opencode-go" }, () =>
			(async function* () {
				active += 1;
				peak = Math.max(peak, active);
				started.push(idx);
				await gates[idx].promise;
				yield { type: "text", text: `ok-${idx}` };
				yield { type: "finish", reason: { kind: "stop" } };
				active -= 1;
			})(),
		);
		for await (const chunk of stream) {
			chunks.push(chunk);
		}
		return chunks;
	}

	const runs = [run(0), run(1), run(2), run(3)];
	await Promise.resolve();
	await Promise.resolve();

	assert.deepEqual(started, [0, 1]);
	assert.equal(peak, 2);

	gates[0].resolve();
	await runs[0];
	await Promise.resolve();
	assert.deepEqual(started, [0, 1, 2]);

	gates[1].resolve();
	gates[2].resolve();
	gates[3].resolve();
	await Promise.all(runs);

	assert.equal(peak, 2);
	assert.equal(active, 0);
	assert.equal(fake.pendingTimers, 0);
	ctx.dispose();
});

test("staggers request starts by minStartIntervalMs", async () => {
	const fake = createFakeClock(1000);
	const gate = createProviderGate(
		normalizeConfig({ maxConcurrent: 4, minStartIntervalMs: 250 }),
		fake.clock,
	);

	const acquiredAt = [];
	const p1 = gate.acquire().then((rel) => {
		acquiredAt.push(fake.now);
		return rel;
	});
	const p2 = gate.acquire().then((rel) => {
		acquiredAt.push(fake.now);
		return rel;
	});
	const p3 = gate.acquire().then((rel) => {
		acquiredAt.push(fake.now);
		return rel;
	});

	const r1 = await p1;
	assert.deepEqual(acquiredAt, [1000]);

	fake.advance(249);
	await Promise.resolve();
	assert.deepEqual(acquiredAt, [1000]);

	fake.advance(1);
	const r2 = await p2;
	assert.deepEqual(acquiredAt, [1000, 1250]);

	fake.advance(250);
	const r3 = await p3;
	assert.deepEqual(acquiredAt, [1000, 1250, 1500]);

	r1();
	r2();
	r3();
	assert.equal(fake.pendingTimers, 0);
});

test("RATE_LIMIT finish chunk applies shared cooldown and releases slot immediately", async () => {
	const fake = createFakeClock(5000);
	const ctx = createMockCtx();
	apply(
		ctx,
		{
			providers: ["opencode-go"],
			maxConcurrent: 1,
			minStartIntervalMs: 0,
			rateLimitCooldownMs: 2000,
			maxCooldownMs: 10000,
		},
		{ clock: fake.clock },
	);

	const startedAt = [];
	const firstDone = Promise.withResolvers();

	const firstRun = (async () => {
		const stream = ctx.stream({ provider: "opencode-go" }, () =>
			(async function* () {
				startedAt.push(["first", fake.now]);
				await firstDone.promise;
				yield {
					type: "finish",
					reason: {
						kind: "error",
						failure: { code: "RATE_LIMIT", message: "429" },
					},
				};
			})(),
		);
		for await (const _chunk of stream) {
			// consume
		}
	})();

	const secondRun = (async () => {
		const stream = ctx.stream({ provider: "opencode-go" }, () =>
			(async function* () {
				startedAt.push(["second", fake.now]);
				yield { type: "finish", reason: { kind: "stop" } };
			})(),
		);
		for await (const _chunk of stream) {
			// consume
		}
	})();

	await Promise.resolve();
	assert.deepEqual(startedAt, [["first", 5000]]);

	firstDone.resolve();
	await firstRun;

	fake.advance(1999);
	await Promise.resolve();
	assert.deepEqual(startedAt, [["first", 5000]]);

	fake.advance(1);
	await secondRun;
	assert.deepEqual(startedAt, [
		["first", 5000],
		["second", 7000],
	]);
	assert.equal(fake.pendingTimers, 0);
	ctx.dispose();
});

test("aborted queued waiter rejects without invoking downstream or leaking permits", async () => {
	const fake = createFakeClock(1000);
	const ctx = createMockCtx();
	apply(
		ctx,
		{
			providers: ["opencode-go"],
			maxConcurrent: 1,
			minStartIntervalMs: 0,
		},
		{ clock: fake.clock },
	);

	const hold = Promise.withResolvers();
	const firstRun = (async () => {
		const stream = ctx.stream({ provider: "opencode-go" }, () =>
			(async function* () {
				await hold.promise;
				yield { type: "finish", reason: { kind: "stop" } };
			})(),
		);
		for await (const _chunk of stream) {
			// consume
		}
	})();

	let abortedDownstreamCalled = false;
	const ac = new AbortController();
	const abortedRun = (async () => {
		const stream = ctx.stream({ provider: "opencode-go", signal: ac.signal }, () => {
			abortedDownstreamCalled = true;
			return (async function* () {})();
		});
		for await (const _chunk of stream) {
			// consume
		}
	})();

	await Promise.resolve();
	const customReason = new Error("cancelled");
	ac.abort(customReason);

	await assert.rejects(abortedRun, (err) => err === customReason);
	assert.equal(abortedDownstreamCalled, false);

	hold.resolve();
	await firstRun;

	let thirdCalled = false;
	const thirdStream = ctx.stream({ provider: "opencode-go" }, () => {
		thirdCalled = true;
		return (async function* () {
			yield { type: "finish", reason: { kind: "stop" } };
		})();
	});
	for await (const _chunk of thirdStream) {
		// consume
	}
	assert.equal(thirdCalled, true);
	ctx.dispose();
});

test("abort right after acquire skips downstream next() and releases permit", async () => {
	const fake = createFakeClock(1000);
	const ctx = createMockCtx();
	apply(
		ctx,
		{
			providers: ["opencode-go"],
			maxConcurrent: 1,
			minStartIntervalMs: 0,
		},
		{ clock: fake.clock },
	);

	const ac = new AbortController();
	let nextCalled = false;
	const stream = ctx.stream({ provider: "opencode-go", signal: ac.signal }, () => {
		nextCalled = true;
		return (async function* () {
			yield { type: "finish", reason: { kind: "stop" } };
		})();
	});

	const firstNext = stream.next();
	const reason = new Error("aborted-in-microtask");
	ac.abort(reason);

	await assert.rejects(firstNext, (err) => err === reason);
	assert.equal(nextCalled, false);

	let subsequentRan = false;
	const stream2 = ctx.stream({ provider: "opencode-go" }, () => {
		subsequentRan = true;
		return (async function* () {
			yield { type: "finish", reason: { kind: "stop" } };
		})();
	});
	for await (const _chunk of stream2) {
		// consume
	}
	assert.equal(subsequentRan, true);
	ctx.dispose();
});

test("hot reload preserves in-flight count and queued streams without releasing burst", async () => {
	const fake = createFakeClock(1000);
	const sharedLlm = {};
	const ctx1 = createMockCtx(sharedLlm);
	apply(
		ctx1,
		{
			providers: ["opencode-go"],
			maxConcurrent: 2,
			minStartIntervalMs: 0,
		},
		{ clock: fake.clock },
	);

	let active = 0;
	let peak = 0;
	const started = [];
	const holds = Array.from({ length: 6 }, () => Promise.withResolvers());

	function startStream(ctx, idx) {
		return (async () => {
			const stream = ctx.stream({ provider: "opencode-go" }, () =>
				(async function* () {
					active += 1;
					peak = Math.max(peak, active);
					started.push(idx);
					await holds[idx].promise;
					yield { type: "finish", reason: { kind: "stop" } };
					active -= 1;
				})(),
			);
			for await (const _chunk of stream) {
				// consume
			}
		})();
	}

	const runs = [0, 1, 2, 3, 4].map((i) => startStream(ctx1, i));
	await Promise.resolve();
	await Promise.resolve();
	assert.deepEqual(started, [0, 1]);

	// Simulate Cordis fiber.update(): dispose old fiber, mount new fiber on same llm service.
	ctx1.dispose();
	const ctx2 = createMockCtx(sharedLlm);
	apply(
		ctx2,
		{
			providers: ["opencode-go"],
			maxConcurrent: 2,
			minStartIntervalMs: 0,
			maxCooldownMs: 5000,
		},
		{ clock: fake.clock },
	);

	// New stream on reloaded fiber must queue behind existing active + queued streams.
	runs.push(startStream(ctx2, 5));
	await Promise.resolve();
	await Promise.resolve();
	assert.deepEqual(started, [0, 1]);
	assert.equal(peak, 2);

	// Increasing maxConcurrent on another reload admits additional queued streams smoothly.
	ctx2.dispose();
	const ctx3 = createMockCtx(sharedLlm);
	apply(
		ctx3,
		{
			providers: ["opencode-go"],
			maxConcurrent: 3,
			minStartIntervalMs: 0,
		},
		{ clock: fake.clock },
	);
	await Promise.resolve();
	await Promise.resolve();
	assert.deepEqual(started, [0, 1, 2]);
	assert.equal(peak, 3);

	for (const h of holds) h.resolve();
	await Promise.all(runs);
	assert.equal(active, 0);
	assert.equal(peak, 3);
	ctx3.dispose();
});

test("snapshotted waterfall listener passes through after plugin disposal", async () => {
	const fake = createFakeClock(1000);
	const ctx = createMockCtx();
	apply(
		ctx,
		{
			providers: ["opencode-go"],
			maxConcurrent: 1,
			minStartIntervalMs: 0,
		},
		{ clock: fake.clock },
	);

	const snapshotted = ctx.captureListener();
	ctx.dispose();

	const result = snapshotted({ provider: "opencode-go" }, () => "bypassed-after-dispose");
	assert.equal(result, "bypassed-after-dispose");
});

test("releases permit on early consumer break and passes unlisted providers through", async () => {
	const fake = createFakeClock(1000);
	const ctx = createMockCtx();
	apply(
		ctx,
		{
			providers: ["opencode-go"],
			maxConcurrent: 1,
			minStartIntervalMs: 0,
		},
		{ clock: fake.clock },
	);

	const other = ctx.stream({ provider: "other-provider" }, () => "passthrough");
	assert.equal(other, "passthrough");

	const stream1 = ctx.stream({ provider: "opencode-go" }, () =>
		(async function* () {
			yield { type: "text", text: "1" };
			yield { type: "text", text: "2" };
		})(),
	);
	for await (const chunk of stream1) {
		assert.equal(chunk.text, "1");
		break;
	}

	let secondRan = false;
	const stream2 = ctx.stream({ provider: "opencode-go" }, () =>
		(async function* () {
			secondRan = true;
			yield { type: "finish", reason: { kind: "stop" } };
		})(),
	);
	for await (const _chunk of stream2) {
		// consume
	}
	assert.equal(secondRan, true);
	ctx.dispose();
});

test("providerRetryAfterMs is respected up to maxCooldownMs and reschedules pending pump", async () => {
	const fake = createFakeClock(2000);
	const gate = createProviderGate(
		normalizeConfig({
			maxConcurrent: 2,
			minStartIntervalMs: 250,
			rateLimitCooldownMs: 2000,
			maxCooldownMs: 5000,
		}),
		fake.clock,
	);

	const r1 = await gate.acquire();
	const acquired2 = [];
	const p2 = gate.acquire().then((rel) => {
		acquired2.push(fake.now);
		return rel;
	});

	// pumpTimer is scheduled for 2250ms; trigger a 429 with 99999ms retryAfter (clamped to 5000ms).
	fake.advance(100);
	gate.noteRateLimit(99999);
	r1();

	fake.advance(4999);
	await Promise.resolve();
	assert.deepEqual(acquired2, []);

	fake.advance(1);
	const r2 = await p2;
	assert.deepEqual(acquired2, [7100]);
	r2();
	assert.equal(fake.pendingTimers, 0);
});

test("default clock is monotonic and ignores backward Date.now jumps", async () => {
	const origDateNow = Date.now;
	let fakeWall = 1_700_000_000_000;
	Date.now = () => fakeWall;
	try {
		const gate = createProviderGate(
			normalizeConfig({ maxConcurrent: 2, minStartIntervalMs: 15 }),
		);
		const r1 = await gate.acquire();
		// Jump wall clock backward by 1 hour.
		fakeWall -= 3_600_000;
		const t0 = performance.now();
		const r2 = await gate.acquire();
		const elapsed = performance.now() - t0;
		assert.ok(elapsed < 500, `expected short monotonic wait, got ${elapsed}ms`);
		r1();
		r2();
	} finally {
		Date.now = origDateNow;
	}
});
