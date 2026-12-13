const DEFAULT_MAX_CONCURRENT = 5;
const DEFAULT_MIN_START_INTERVAL_MS = 250;
const DEFAULT_RATE_LIMIT_COOLDOWN_MS = 2000;
const DEFAULT_MAX_COOLDOWN_MS = 15000;

const ALLOWED_CONFIG_KEYS = new Set([
	"providers",
	"maxConcurrent",
	"minStartIntervalMs",
	"rateLimitCooldownMs",
	"maxCooldownMs",
]);

// Keyed by the process-scoped LlmRuntime (fallback to ctx) so hot reloads preserve in-flight counts and queues.
const gatesByOwner = new WeakMap();

function abortReason(signal) {
	if (signal?.reason !== undefined) return signal.reason;
	const error = new Error("The operation was aborted.");
	error.name = "AbortError";
	return error;
}

function assertPositiveInt(value, field) {
	if (!Number.isSafeInteger(value) || value < 1) {
		throw new Error(`llm-concurrency: ${field} must be a positive integer`);
	}
	return value;
}

function assertNonNegativeFinite(value, field) {
	if (typeof value !== "number" || !Number.isFinite(value) || value < 0) {
		throw new Error(`llm-concurrency: ${field} must be a non-negative finite number`);
	}
	return value;
}

export function normalizeConfig(raw = {}) {
	if (raw === null || typeof raw !== "object" || Array.isArray(raw)) {
		throw new Error("llm-concurrency: config must be an object");
	}
	for (const key of Object.keys(raw)) {
		if (!ALLOWED_CONFIG_KEYS.has(key)) {
			throw new Error(`llm-concurrency: unknown config key "${key}"`);
		}
	}

	let providers = null;
	if (raw.providers !== undefined) {
		if (
			!Array.isArray(raw.providers) ||
			raw.providers.length === 0 ||
			raw.providers.some((p) => typeof p !== "string" || p.length === 0)
		) {
			throw new Error("llm-concurrency: providers must be a non-empty array of strings");
		}
		providers = new Set(raw.providers);
	}

	const maxConcurrent =
		raw.maxConcurrent === undefined
			? DEFAULT_MAX_CONCURRENT
			: assertPositiveInt(raw.maxConcurrent, "maxConcurrent");
	const minStartIntervalMs =
		raw.minStartIntervalMs === undefined
			? DEFAULT_MIN_START_INTERVAL_MS
			: assertNonNegativeFinite(raw.minStartIntervalMs, "minStartIntervalMs");
	const rateLimitCooldownMs =
		raw.rateLimitCooldownMs === undefined
			? DEFAULT_RATE_LIMIT_COOLDOWN_MS
			: assertNonNegativeFinite(raw.rateLimitCooldownMs, "rateLimitCooldownMs");
	const maxCooldownMs =
		raw.maxCooldownMs === undefined
			? DEFAULT_MAX_COOLDOWN_MS
			: assertNonNegativeFinite(raw.maxCooldownMs, "maxCooldownMs");

	return {
		providers,
		maxConcurrent,
		minStartIntervalMs,
		rateLimitCooldownMs,
		maxCooldownMs,
	};
}

export function createProviderGate(initialConfig, clock = {}) {
	const now = clock.now ?? (() => performance.now());
	const schedule = clock.setTimeout ?? setTimeout;
	const cancel = clock.clearTimeout ?? clearTimeout;

	let config = initialConfig;
	let inFlight = 0;
	let nextAllowedStartAt = -Infinity;
	let pumpTimer = null;
	const queue = [];

	function clearPumpTimer() {
		if (pumpTimer !== null) {
			cancel(pumpTimer);
			pumpTimer = null;
		}
	}

	function pump() {
		if (queue.length === 0) {
			clearPumpTimer();
			return;
		}

		while (queue.length > 0 && inFlight < config.maxConcurrent) {
			const current = now();
			const waitMs = nextAllowedStartAt - current;
			if (waitMs > 0) {
				if (pumpTimer === null) {
					pumpTimer = schedule(() => {
						pumpTimer = null;
						pump();
					}, waitMs);
				}
				return;
			}

			const waiter = queue.shift();
			if (waiter.signal && waiter.onAbort) {
				waiter.signal.removeEventListener("abort", waiter.onAbort);
			}
			// Guard against synchronous reentrancy when an earlier abort listener frees a slot before onAbort runs.
			if (waiter.signal?.aborted) {
				waiter.reject(abortReason(waiter.signal));
				continue;
			}

			inFlight += 1;
			if (config.minStartIntervalMs > 0) {
				nextAllowedStartAt = Math.max(nextAllowedStartAt, current + config.minStartIntervalMs);
			}

			let released = false;
			const release = () => {
				if (released) return;
				released = true;
				inFlight -= 1;
				pump();
			};
			waiter.resolve(release);
		}

		if (queue.length === 0) {
			clearPumpTimer();
		}
	}

	function acquire(signal) {
		if (signal?.aborted) {
			return Promise.reject(abortReason(signal));
		}

		return new Promise((resolve, reject) => {
			const waiter = {
				signal,
				resolve,
				reject,
				onAbort: null,
			};

			if (signal) {
				waiter.onAbort = () => {
					const idx = queue.indexOf(waiter);
					if (idx === -1) return;
					queue.splice(idx, 1);
					if (queue.length === 0) clearPumpTimer();
					reject(abortReason(signal));
				};
				signal.addEventListener("abort", waiter.onAbort, { once: true });
			}

			queue.push(waiter);
			pump();
		});
	}

	function noteRateLimit(providerRetryAfterMs) {
		const requested =
			typeof providerRetryAfterMs === "number" &&
			Number.isFinite(providerRetryAfterMs) &&
			providerRetryAfterMs > 0
				? providerRetryAfterMs
				: config.rateLimitCooldownMs;
		const cooldownMs = Math.min(requested, config.maxCooldownMs);
		if (cooldownMs <= 0) return;

		const target = now() + cooldownMs;
		if (target > nextAllowedStartAt) {
			nextAllowedStartAt = target;
			if (pumpTimer !== null) {
				clearPumpTimer();
				pump();
			}
		}
	}

	function updateConfig(nextConfig) {
		config = nextConfig;
		const maxDeadline = now() + Math.max(config.maxCooldownMs, config.minStartIntervalMs);
		if (nextAllowedStartAt > maxDeadline) {
			nextAllowedStartAt = maxDeadline;
			if (pumpTimer !== null) {
				clearPumpTimer();
			}
		}
		pump();
	}

	return {
		acquire,
		noteRateLimit,
		updateConfig,
	};
}

function gatedStream(gate, signal, next) {
	return (async function* () {
		const release = await gate.acquire(signal);
		try {
			signal?.throwIfAborted();
			for await (const chunk of next()) {
				if (
					chunk?.type === "finish" &&
					chunk.reason?.kind === "error" &&
					chunk.reason.failure?.code === "RATE_LIMIT"
				) {
					gate.noteRateLimit(chunk.reason.failure.providerRetryAfterMs);
				}
				yield chunk;
			}
		} finally {
			release();
		}
	})();
}

export const name = "llm-concurrency";
export const inject = ["llm"];

export function apply(ctx, rawConfig = {}, internals = {}) {
	const config = normalizeConfig(rawConfig);
	const owner = ctx.llm ?? ctx.root ?? ctx;
	let gates = gatesByOwner.get(owner);
	if (!gates) {
		gates = new Map();
		gatesByOwner.set(owner, gates);
	} else {
		for (const gate of gates.values()) {
			gate.updateConfig(config);
		}
	}

	let disposed = false;

	function gateFor(provider) {
		let gate = gates.get(provider);
		if (!gate) {
			gate = createProviderGate(config, internals.clock);
			gates.set(provider, gate);
		}
		return gate;
	}

	const disposeListener = ctx.on("llm/stream", (options, next) => {
		if (disposed) return next();
		const provider = options?.provider;
		if (typeof provider !== "string" || provider.length === 0) return next();
		if (config.providers !== null && !config.providers.has(provider)) return next();
		return gatedStream(gateFor(provider), options.signal, next);
	});

	ctx.effect(() => () => {
		disposed = true;
		disposeListener();
	}, "llm-concurrency: detach stream listener");
}
