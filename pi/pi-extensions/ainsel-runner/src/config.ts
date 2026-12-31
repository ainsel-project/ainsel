/**
 * Every environment tunable the runner reads, in one place.
 *
 * All of them are read lazily at call time, never snapshotted at import:
 * `TOOL_RESULT_MAX_CHARS` and `EVENT_DATA_MAX_CHARS` are documented as lazy in
 * the extension README, and the same laziness keeps every accessor testable by
 * mutating `process.env` between cases.
 */

import { logError } from "./logging.ts";



/**
 * The stable phrase in the nack message for a turn the timer killed. The hub
 * derives a run's provenance from it (`IsTurnTimeoutError`,
 * services/hub/internal/eventqueue/timeout.go): a completed task whose retained
 * error matches it finished *after* an attempt hit the ceiling, and the console
 * badges it (#392). Both sides assert the literal — the hub in Go,
 * turn-timeout.test.ts here — so renaming the phrase fails a suite instead of
 * quietly un-badging timed-out runs.
 */
export const TURN_TIMEOUT_MARKER = "Turn timed out after";

/** The nack message for a turn the timer killed, at the given ceiling. */
export function turnTimeoutMessage(turnTimeoutMs: number): string {
	return `${TURN_TIMEOUT_MARKER} ${turnTimeoutMs}ms`;
}

/** Default per-text-block cap for toolResult content (chars). */
const TOOL_RESULT_MAX_CHARS_DEFAULT = 16_000;

const EVENT_DATA_MAX_CHARS_DEFAULT = 16_000;

/**
 * Resolve the raw-event-payload cap from the `EVENT_DATA_MAX_CHARS` env var,
 * falling back to EVENT_DATA_MAX_CHARS_DEFAULT for unset/invalid values.
 */
export function resolveEventDataMaxChars(): number {
	const env = process.env.EVENT_DATA_MAX_CHARS;
	if (env) {
		const n = parseInt(env, 10);
		if (!Number.isNaN(n) && n > 0) return n;
	}
	return EVENT_DATA_MAX_CHARS_DEFAULT;
}

/**
 * Resolve the per-text-block cap from the `TOOL_RESULT_MAX_CHARS` env var,
 * read lazily at call time so tests can override it without module reload.
 * Falls back to 16 000 when unset or invalid.
 */
export function resolveToolResultMaxChars(): number {
	const env = process.env.TOOL_RESULT_MAX_CHARS;
	if (env) {
		const n = parseInt(env, 10);
		if (!Number.isNaN(n) && n > 0) return n;
	}
	return TOOL_RESULT_MAX_CHARS_DEFAULT;
}


/**
 * Read one integer tunable with the semantics the six duplicated IIFEs had:
 * `parseInt` (so "12abc" is 12), and the raw value is used only when it is a
 * finite number greater than 0 — anything else (unset, "", "abc", "0", "-5")
 * falls back to the default.
 */
export function envInt(name: string, fallback: number): number {
	const env = process.env[name];
	if (env) {
		const n = parseInt(env, 10);
		if (!Number.isNaN(n) && n > 0) return n;
	}
	return fallback;
}

/** Base NACK backoff (ms) sent to the hub, which doubles it per attempt. */
export function resolveNakDelayMs(): number {
	return envInt("NAK_DELAY_MS", 60 * 1000);
}

/** Per-request timeout (ms) for task-messages POSTs. Node fetch has no default
 *  timeout; without this a stalled hub connection could delay ack indefinitely. */
export function resolvePostTimeoutMs(): number {
	return envInt("POST_TIMEOUT_MS", 10_000); // 10 seconds default
}

/** Maximum time (ms) to wait for a single LLM turn before giving up.
 *  Prevents tasks from hanging forever if the LLM stalls. */
export function resolveTurnTimeoutMs(): number {
	return envInt("TURN_TIMEOUT_MS", 10 * 60 * 1000); // 10 minutes default
}

/** Maximum time (ms) to wait for an aborted turn to settle before proceeding.
 *  Backstop only — after ctx.abort() the run should settle in milliseconds. */
export function resolveTurnSettleTimeoutMs(): number {
	return envInt("TURN_SETTLE_TIMEOUT_MS", 10 * 1000); // 10 seconds default
}


/** Resolve the configured LLM model from the environment: the canonical
 *  provider-neutral AINSEL_LLM_MODEL wins; the legacy OLLAMA_CLOUD_MODEL
 *  alias is accepted while the dual-write window is open (issue #96). */
export function resolveModelEnv(env: NodeJS.ProcessEnv = process.env): string {
	return env.AINSEL_LLM_MODEL?.trim() || env.OLLAMA_CLOUD_MODEL?.trim() || "";
}

/**
 * Resolve the operator's pricing declaration, `AINSEL_LLM_PRICED` (issue #339).
 * The agent-operator writes `"true"` when the model has a price (`spec.llm.cost`
 * is set — including an explicit all-zero price — or the provider is one of pi's
 * built-ins, whose own catalog supplies the rates) and `"false"` when it does
 * not. Only the literal `"false"` (case- and whitespace-tolerant) means
 * unpriced: unset or unparseable values resolve to *priced* — fail open, so a
 * new runner against an old operator, or a custom agent image built outside
 * this repo, keeps reporting what it reports today instead of silently
 * blanking the cost of agents that are priced. The declaration only ever
 * suppresses pi's arithmetic zero — a non-zero figure pi computed from a rate it
 * does have stays reported (see costOf).
 */
export function resolveLlmPriced(env: NodeJS.ProcessEnv = process.env): boolean {
	return env.AINSEL_LLM_PRICED?.trim().toLowerCase() !== "false";
}

export function requiredEnv(name: string): string {
	const v = process.env[name];
	if (!v) {
		logError(`${name} is required; ainsel-runner cannot start`);
		throw new Error(`${name} is required`);
	}
	return v;
}

/** Like requiredEnv(), but for the model contract: resolves AINSEL_LLM_MODEL
 *  with the legacy OLLAMA_CLOUD_MODEL alias (issue #96) and fails loudly
 *  when neither is set — there is no default model. */
export function requiredModel(): string {
	const v = resolveModelEnv();
	if (!v) {
		logError("AINSEL_LLM_MODEL is required; ainsel-runner cannot start");
		throw new Error("AINSEL_LLM_MODEL is required");
	}
	return v;
}

/**
 * resolveInternalToken returns the credential the runner sends to the hub's
 * internal endpoints (task fetch, ack, nack, task logs and messages).
 *
 * It prefers AINSEL_AGENT_TOKEN, the agent's own token, which the
 * agent-operator injects from the agent's token Secret: the hub reads the
 * calling agent from it (issue #458). Without one — an operator that predates
 * agent tokens — it falls back to the shared HUB_INTERNAL_VALIDATE_SECRET.
 * hubAuthHeaders picks the matching header. The legacy AGENT_TOKEN name was
 * removed: it carried the shared secret under a misleading per-agent-sounding
 * name and a mis-set value broke the claim path (incident 2026-08-07).
 */
export function resolveInternalToken(env: NodeJS.ProcessEnv = process.env): string {
	const token = env.AINSEL_AGENT_TOKEN || env.HUB_INTERNAL_VALIDATE_SECRET;
	if (!token) {
		throw new Error("HUB_INTERNAL_VALIDATE_SECRET is not set (and no AINSEL_AGENT_TOKEN)");
	}
	return token;
}

/** An agent token has the shape "agt.<agent>.<secret>" (shared/api/agenttoken). */
const AGENT_TOKEN_PREFIX = "agt.";

/**
 * hubAuthHeaders is the auth header for a token from resolveInternalToken:
 * X-Agent-Token for the agent's own token, X-Internal-Token for the shared
 * secret.
 */
export function hubAuthHeaders(token: string): Record<string, string> {
	return token.startsWith(AGENT_TOKEN_PREFIX) ? { "X-Agent-Token": token } : { "X-Internal-Token": token };
}
