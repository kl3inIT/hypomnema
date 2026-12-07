// A pi extension that prunes old tool results after the prompt-cache TTL expires, without calling an LLM
// (issue #2328). Installed root-owned by coordinatorsync and given to every chat's pi by hypomnema-pi with
// --extension.
//
// Baseline measurement on zm (v0.9.182, 2026-12-07, 7d Bot chats): 83.7% of message characters in the top 10
// active chats are tool_result outputs, and 75 cold wakes after >=1h idle cost $159.86 in 1h cache writes
// (34 of them in the 16k-80k token band below idlecompact.go's 80k floor).
//
// Every rule comes from OpenClaw and Hermes:
// - Hook seam: pi's `context` event mutates only the outbound request (the raw session history stays intact, as
//   in deploy/coordinator/pi-image-eviction.mts:6-8); `message_end` refreshes the cache-TTL clock on successful
//   assistant responses only (OpenClaw docs/concepts/session-pruning.md:73); `session_compact` drops projections
//   for compacted history (OpenClaw docs/concepts/session-pruning.md:95).
// - Persistence across restarts: pruned projections and lastTouchAt are stored in a custom session entry via
//   pi.appendEntry and restored from sessionManager.getBranch() so follow-up turns and pi idle restarts replay
//   identical bytes and re-hit prompt cache (OpenClaw docs/concepts/session-pruning.md:77-98).
// - TTL and reclaim gate: 1h TTL matches Anthropic's 1h prompt-cache TTL (OpenClaw docs/concepts/session-pruning.md:124,
//   internal/controlplane/coordinator/idlecompact.go:15); a cold-cache prune commits only when it reclaims at least
//   RECLAIM_MIN_CHARS (64,000 chars ~= 16,000 tokens; Hermes agent/context_compressor_prune.py:22, 173-175).
// - Two-stage trim on toolResult text blocks only: soft-trim (>4,000 chars -> keep first 1,500 + last 1,500 chars)
//   at >=30% context usage; hard-clear (>200 chars -> 1-line stub) when still >=50% context and >=50,000 prunable
//   chars remain (OpenClaw docs/concepts/session-pruning.md:74-76).
// - Fail-safe original backup + error tail: before committing a stub, write the full original text to
//   <sessionDir>/pruned/<id>.txt and name the path in the stub; if the write fails, leave that result whole. For
//   failed tool results (isError), keep the last non-empty line in the stub so the model does not re-run the call
//   (Hermes agent/context_compressor_prune.py:32-48, 166-168).
// - Protected regions: never prune before the first user message (bootstrap reads), never prune the last 3
//   assistant turns (OpenClaw docs/concepts/session-pruning.md:100), never prune the running turn from the last
//   user message onward or split parallel tool results (Hermes agent/context_compressor_prune.py:75-91, 163-165),
//   and never strip image blocks (pi-image-eviction.mts owns images; OpenClaw docs/concepts/session-pruning.md:106-113).
import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

export const ENTRY_TYPE = "hypomnema:cache-ttl-prune";
export const TTL_MS = 60 * 60 * 1000; // 1h (Anthropic 1h prompt-cache TTL)
export const DEFAULT_CONTEXT_WINDOW = 200_000;
export const CHARS_PER_TOKEN = 4;
export const IMAGE_ESTIMATE_CHARS = 8_000; // OpenClaw tool-result-truncation.ts:51 (CACHE_TTL_IMAGE_CHARS)
export const SOFT_TRIM_RATIO = 0.3;
export const HARD_CLEAR_RATIO = 0.5;
export const SOFT_TRIM_MAX_CHARS = 4_000;
export const SOFT_TRIM_HEAD_CHARS = 1_500;
export const SOFT_TRIM_TAIL_CHARS = 1_500;
export const HARD_CLEAR_MIN_CHARS = 200;
export const HARD_CLEAR_MIN_PRUNABLE_CHARS = 50_000;
export const RECLAIM_MIN_CHARS = 64_000; // ~16,000 tokens (Hermes _COLD_CACHE_MIN_RECLAIM_TOKENS)
export const KEEP_LAST_ASSISTANT = 3;
export const ERROR_TAIL_MAX_CHARS = 120;

export type Part = { type: string; text?: string; data?: string; [key: string]: unknown };
export type Message = {
	role: string;
	toolCallId?: string;
	toolName?: string;
	isError?: boolean;
	stopReason?: string;
	timestamp?: number;
	content?: string | Part[];
	[key: string]: unknown;
};

export type BranchEntry = {
	type: string;
	customType?: string;
	data?: unknown;
	message?: Message;
};

export type PruneState = {
	lastTouchAt: number;
	projections: Map<string, string>;
};

export type PruneOptions = {
	now: number;
	contextWindow?: number;
	ttlMs?: number;
	reclaimMinChars?: number;
	saveOriginal?: (toolCallId: string, originalText: string) => string | undefined;
};

export type PruneResult = {
	messages: Message[] | undefined;
	committed: boolean;
	prunedCount: number;
	reclaimedChars: number;
};

// Extract the text payload of a message (ignoring non-text blocks such as images).
function extractText(content: string | Part[] | undefined): string {
	if (typeof content === "string") return content;
	if (!Array.isArray(content)) return "";
	let out = "";
	for (const p of content) {
		if (p?.type === "text" && typeof p.text === "string") {
			out = out ? `${out}\n${p.text}` : p.text;
		}
	}
	return out;
}

function estimateMessageChars(m: Message): number {
	if (typeof m.content === "string") return m.content.length;
	if (!Array.isArray(m.content)) return 0;
	let total = 0;
	for (const p of m.content) {
		if (p?.type === "text" && typeof p.text === "string") {
			total += p.text.length;
		} else if (p?.type === "image") {
			total += IMAGE_ESTIMATE_CHARS;
		} else if (p?.type === "toolCall") {
			total += JSON.stringify(p).length;
		}
	}
	return total;
}

// Replace only the text parts of a toolResult, preserving any image or other non-text parts.
function withProjectedText(m: Message, projected: string): Message {
	if (typeof m.content === "string") {
		return { ...m, content: projected };
	}
	if (!Array.isArray(m.content)) {
		return { ...m, content: [{ type: "text", text: projected }] };
	}
	const nonText = m.content.filter((p) => p?.type !== "text");
	return { ...m, content: [{ type: "text", text: projected }, ...nonText] };
}

function lastNonEmptyLine(text: string): string {
	const lines = text.split(/\r?\n/);
	for (let i = lines.length - 1; i >= 0; i--) {
		const trimmed = lines[i].trim();
		if (trimmed) return trimmed;
	}
	return "";
}

export function softTrimText(text: string, savedPath?: string): string {
	const head = text.slice(0, SOFT_TRIM_HEAD_CHARS);
	const tail = text.slice(-SOFT_TRIM_TAIL_CHARS);
	const note = savedPath
		? `\n\n[... trimmed ${text.length.toLocaleString("en-US")} chars; full output saved at ${savedPath} ...]\n\n`
		: `\n\n[... trimmed ${text.length.toLocaleString("en-US")} chars ...]\n\n`;
	return `${head}${note}${tail}`;
}

export function hardClearStub(toolName: string | undefined, text: string, isError: boolean, savedPath?: string): string {
	const name = toolName || "tool";
	const lines = text.split(/\r?\n/).length;
	const saved = savedPath ? ` (full output: ${savedPath})` : "";
	let stub = `[Old ${name} tool result cleared: ${text.length.toLocaleString("en-US")} chars, ${lines} lines${saved}]`;
	if (isError) {
		const tail = lastNonEmptyLine(text);
		if (tail) {
			const clipped = tail.length > ERROR_TAIL_MAX_CHARS ? `${tail.slice(0, ERROR_TAIL_MAX_CHARS - 3)}...` : tail;
			stub += ` | last error line: ${clipped}`;
		}
	}
	return stub;
}

// Sanitize a toolCallId into a safe filename under <sessionDir>/pruned/.
export function safeBackupFilename(toolCallId: string): string {
	const cleaned = toolCallId.replace(/[^A-Za-z0-9_.-]/g, "_").slice(0, 120);
	return `${cleaned || "tool"}.txt`;
}

// Fail-safe disk writer for pruned originals (Hermes context_compressor_prune.py:166-168).
export function createDiskBackupSaver(sessionDir: string | undefined): (id: string, text: string) => string | undefined {
	return (toolCallId: string, originalText: string): string | undefined => {
		if (!sessionDir) return undefined;
		const dir = join(sessionDir, "pruned");
		const filePath = join(dir, safeBackupFilename(toolCallId));
		mkdirSync(dir, { recursive: true, mode: 0o700 });
		if (!existsSync(filePath)) {
			writeFileSync(filePath, originalText, { encoding: "utf8", mode: 0o600 });
		}
		return filePath;
	};
}

// Restore lastTouchAt and active projections from pi's session branch (OpenClaw docs/concepts/session-pruning.md:86-89).
export function restoreStateFromBranch(entries: readonly BranchEntry[]): PruneState {
	let lastTouchAt = 0;
	let projections = new Map<string, string>();

	for (const entry of entries) {
		if (entry.type === "compaction") {
			projections = new Map();
			continue;
		}
		if (entry.type === "custom" && entry.customType === ENTRY_TYPE && entry.data && typeof entry.data === "object") {
			const d = entry.data as { ts?: unknown; projections?: unknown };
			if (typeof d.ts === "number" && d.ts > lastTouchAt) {
				lastTouchAt = d.ts;
			}
			if (d.projections && typeof d.projections === "object") {
				projections = new Map();
				for (const [k, v] of Object.entries(d.projections as Record<string, unknown>)) {
					if (typeof v === "string") projections.set(k, v);
				}
			}
			continue;
		}
		if (entry.type === "message" && entry.message?.role === "assistant") {
			const m = entry.message;
			if (m.stopReason !== "error" && m.stopReason !== "aborted" && typeof m.timestamp === "number" && m.timestamp > lastTouchAt) {
				lastTouchAt = m.timestamp;
			}
		}
	}

	return { lastTouchAt, projections };
}

// Apply already-committed projections without starting a new pruning round.
function applyExistingProjections(messages: Message[], projections: Map<string, string>): Message[] | undefined {
	if (projections.size === 0) return undefined;
	let out: Message[] | undefined;
	for (let i = 0; i < messages.length; i++) {
		const m = messages[i];
		if (m.role !== "toolResult" || !m.toolCallId) continue;
		const projected = projections.get(m.toolCallId);
		if (projected === undefined) continue;
		if (!out) out = messages.slice();
		out[i] = withProjectedText(m, projected);
	}
	return out;
}

// Find indices of toolResult messages eligible for pruning.
function eligibleToolResultIndices(messages: Message[]): number[] {
	let firstUser = -1;
	let lastUser = -1;
	const assistantIndices: number[] = [];

	for (let i = 0; i < messages.length; i++) {
		const role = messages[i].role;
		if (role === "user") {
			if (firstUser === -1) firstUser = i;
			lastUser = i;
		} else if (role === "assistant") {
			assistantIndices.push(i);
		}
	}

	if (firstUser === -1 || assistantIndices.length <= KEEP_LAST_ASSISTANT) {
		return [];
	}

	const assistantCutoff = assistantIndices[assistantIndices.length - KEEP_LAST_ASSISTANT];
	const cutoff = Math.min(assistantCutoff, lastUser);
	const eligible: number[] = [];
	for (let i = firstUser + 1; i < cutoff; i++) {
		const m = messages[i];
		if (m.role === "toolResult" && m.toolCallId) {
			eligible.push(i);
		}
	}
	return eligible;
}

// Prune eligible old tool results when the prompt-cache TTL has expired; always replay existing projections.
export function pruneContext(messages: Message[], state: PruneState, opts: PruneOptions): PruneResult {
	const replayed = applyExistingProjections(messages, state.projections);
	const working = replayed ?? messages;

	const ttlMs = opts.ttlMs ?? TTL_MS;
	const reclaimMinChars = opts.reclaimMinChars ?? RECLAIM_MIN_CHARS;
	const contextWindow = opts.contextWindow && opts.contextWindow > 0 ? opts.contextWindow : DEFAULT_CONTEXT_WINDOW;
	const charWindow = contextWindow * CHARS_PER_TOKEN;

	// Gate 1: cache TTL must have elapsed (and there must be a prior successful turn clock).
	if (state.lastTouchAt <= 0 || opts.now - state.lastTouchAt < ttlMs) {
		return { messages: replayed, committed: false, prunedCount: 0, reclaimedChars: 0 };
	}

	// Gate 2: context usage must be at or above 30% (OpenClaw docs/concepts/session-pruning.md:74).
	let totalChars = 0;
	for (const m of working) totalChars += estimateMessageChars(m);
	if (totalChars / charWindow < SOFT_TRIM_RATIO) {
		return { messages: replayed, committed: false, prunedCount: 0, reclaimedChars: 0 };
	}

	const eligible = eligibleToolResultIndices(working);
	if (eligible.length === 0) {
		return { messages: replayed, committed: false, prunedCount: 0, reclaimedChars: 0 };
	}

	// Stage 1: soft-trim eligible tool results > 4,000 chars.
	type PlanItem = { idx: number; id: string; mode: "soft" | "hard"; currentLen: number; rawText: string };
	const plan = new Map<number, PlanItem>();
	let estimatedAfterSoft = totalChars;

	for (const idx of eligible) {
		const m = working[idx];
		const text = extractText(m.content);
		if (text.length <= SOFT_TRIM_MAX_CHARS) continue;
		const preview = softTrimText(text);
		if (preview.length >= text.length) continue;
		plan.set(idx, {
			idx,
			id: m.toolCallId!,
			mode: "soft",
			currentLen: text.length,
			rawText: extractText(messages[idx].content),
		});
		estimatedAfterSoft -= text.length - preview.length;
	}

	// Stage 2: hard-clear if still >= 50% context and >= 50,000 prunable chars remain.
	let remainingPrunable = 0;
	for (const idx of eligible) {
		const text = extractText(working[idx].content);
		if (text.length > HARD_CLEAR_MIN_CHARS) {
			const item = plan.get(idx);
			remainingPrunable += item ? softTrimText(text).length : text.length;
		}
	}

	if (estimatedAfterSoft / charWindow >= HARD_CLEAR_RATIO && remainingPrunable >= HARD_CLEAR_MIN_PRUNABLE_CHARS) {
		for (const idx of eligible) {
			const m = working[idx];
			const text = extractText(m.content);
			if (text.length <= HARD_CLEAR_MIN_CHARS) continue;
			const preview = hardClearStub(m.toolName, text, Boolean(m.isError));
			if (preview.length >= text.length) continue;
			plan.set(idx, {
				idx,
				id: m.toolCallId!,
				mode: "hard",
				currentLen: text.length,
				rawText: extractText(messages[idx].content),
			});
		}
	}

	if (plan.size === 0) {
		return { messages: replayed, committed: false, prunedCount: 0, reclaimedChars: 0 };
	}

	// Gate 3 (pre-write estimate): check reclaim gate before touching disk.
	let estimatedReclaim = 0;
	for (const item of plan.values()) {
		const m = working[item.idx];
		const preview =
			item.mode === "hard"
				? hardClearStub(m.toolName, item.rawText, Boolean(m.isError))
				: softTrimText(item.rawText);
		estimatedReclaim += Math.max(0, item.currentLen - preview.length);
	}
	if (estimatedReclaim < reclaimMinChars) {
		return { messages: replayed, committed: false, prunedCount: 0, reclaimedChars: 0 };
	}

	// Write originals fail-safely, then compute final projected text.
	const committedEntries: Array<{ idx: number; id: string; projected: string; saved: number }> = [];
	let actualReclaim = 0;

	for (const item of plan.values()) {
		let savedPath: string | undefined;
		if (opts.saveOriginal) {
			try {
				savedPath = opts.saveOriginal(item.id, item.rawText);
			} catch {
				// Fail-safe: leave this tool result whole if its original could not be saved.
				continue;
			}
		}
		const m = working[item.idx];
		const projected =
			item.mode === "hard"
				? hardClearStub(m.toolName, item.rawText, Boolean(m.isError), savedPath)
				: softTrimText(item.rawText, savedPath);
		const saved = item.currentLen - projected.length;
		if (saved <= 0) continue;
		committedEntries.push({ idx: item.idx, id: item.id, projected, saved });
		actualReclaim += saved;
	}

	if (actualReclaim < reclaimMinChars || committedEntries.length === 0) {
		return { messages: replayed, committed: false, prunedCount: 0, reclaimedChars: 0 };
	}

	const out = working.slice();
	for (const entry of committedEntries) {
		state.projections.set(entry.id, entry.projected);
		out[entry.idx] = withProjectedText(out[entry.idx], entry.projected);
	}

	// Keep only projections for toolCallIds still present in this history.
	const activeIds = new Set<string>();
	for (const m of out) {
		if (m.role === "toolResult" && m.toolCallId) activeIds.add(m.toolCallId);
	}
	for (const id of state.projections.keys()) {
		if (!activeIds.has(id)) state.projections.delete(id);
	}

	state.lastTouchAt = opts.now;
	return { messages: out, committed: true, prunedCount: committedEntries.length, reclaimedChars: actualReclaim };
}

// What this extension uses of pi's ExtensionAPI and ExtensionContext (extensions/types.ts).
type PiContext = {
	model?: { contextWindow?: number };
	sessionManager: {
		getSessionId(): string;
		getSessionDir?(): string;
		getBranch?(): BranchEntry[];
	};
};

type Pi = {
	on(
		event: "context",
		handler: (event: { messages: Message[] }, ctx: PiContext) => { messages: Message[] } | undefined,
	): unknown;
	on(event: "message_end", handler: (event: { message?: Message }, ctx: PiContext) => void): unknown;
	on(event: "session_compact", handler: (event: unknown, ctx: PiContext) => void): unknown;
	appendEntry?(customType: string, data?: unknown): void;
};

export default function toolPruning(pi: Pi, nowFn: () => number = Date.now): void {
	let sessionId = "";
	let state: PruneState = { lastTouchAt: 0, projections: new Map() };

	function ensureSession(ctx: PiContext): void {
		const id = ctx.sessionManager.getSessionId();
		if (id === sessionId) return;
		sessionId = id;
		const branch = ctx.sessionManager.getBranch ? ctx.sessionManager.getBranch() : [];
		state = restoreStateFromBranch(branch);
	}

	pi.on("context", (event, ctx) => {
		ensureSession(ctx);
		const sessionDir = ctx.sessionManager.getSessionDir ? ctx.sessionManager.getSessionDir() : undefined;
		const res = pruneContext(event.messages, state, {
			now: nowFn(),
			contextWindow: ctx.model?.contextWindow,
			saveOriginal: sessionDir ? createDiskBackupSaver(sessionDir) : undefined,
		});
		if (res.committed && pi.appendEntry) {
			pi.appendEntry(ENTRY_TYPE, {
				ts: state.lastTouchAt,
				projections: Object.fromEntries(state.projections),
			});
		}
		return res.messages ? { messages: res.messages } : undefined;
	});

	pi.on("message_end", (event, ctx) => {
		ensureSession(ctx);
		const m = event.message;
		if (m?.role === "assistant" && m.stopReason !== "error" && m.stopReason !== "aborted") {
			state.lastTouchAt = typeof m.timestamp === "number" ? m.timestamp : nowFn();
		}
	});

	pi.on("session_compact", (_event, ctx) => {
		ensureSession(ctx);
		state.projections.clear();
	});
}
