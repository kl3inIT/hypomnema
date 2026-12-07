// Tests of pi-tool-pruning.mts (issue #2328): `node --test deploy/coordinator/pi-tool-pruning.test.mts`.
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";

import toolPruning, {
	createDiskBackupSaver,
	ENTRY_TYPE,
	KEEP_LAST_ASSISTANT,
	type BranchEntry,
	type Message,
	pruneContext,
	type PruneState,
	RECLAIM_MIN_CHARS,
	restoreStateFromBranch,
	SOFT_TRIM_HEAD_CHARS,
	SOFT_TRIM_TAIL_CHARS,
	TTL_MS,
} from "./pi-tool-pruning.mts";

function toolMsg(id: string, text: string, opts: { toolName?: string; isError?: boolean; withImage?: boolean } = {}): Message {
	const content: any[] = [{ type: "text", text }];
	if (opts.withImage) {
		content.push({ type: "image", data: "IMGDATA", mimeType: "image/png" });
	}
	return {
		role: "toolResult",
		toolCallId: id,
		toolName: opts.toolName ?? "bash",
		isError: opts.isError ?? false,
		content,
	};
}

// Build a conversation with `n` tool turns (assistant + toolResult), followed by a new user turn at the end.
function makeConversation(n: number, payloadChars: number, opts: { isErrorAt?: number; withImageAt?: number } = {}): Message[] {
	const msgs: Message[] = [{ role: "user", content: "start task", timestamp: 1_000 }];
	for (let i = 1; i <= n; i++) {
		msgs.push({ role: "assistant", content: [{ type: "toolCall", id: `call_${i}`, name: "bash" }], timestamp: 1_000 + i * 10 });
		const body =
			opts.isErrorAt === i
				? `${"X".repeat(payloadChars)}\nfatal: permission denied on /tmp/foo\n   \n`
				: `HEAD_${i}_` + "A".repeat(payloadChars) + `_TAIL_${i}`;
		msgs.push(
			toolMsg(`call_${i}`, body, {
				isError: opts.isErrorAt === i,
				withImage: opts.withImageAt === i,
			}),
		);
	}
	msgs.push({ role: "user", content: "next question after idle", timestamp: 10_000_000 });
	return msgs;
}

function textOf(m: Message): string {
	if (typeof m.content === "string") return m.content;
	if (!Array.isArray(m.content)) return "";
	return m.content
		.filter((p) => p.type === "text")
		.map((p) => p.text ?? "")
		.join("\n");
}

test("warm cache (before TTL) does not prune", () => {
	const msgs = makeConversation(10, 40_000);
	const state: PruneState = { lastTouchAt: 1_000_000, projections: new Map() };
	const res = pruneContext(msgs, state, { now: 1_000_000 + TTL_MS - 1, contextWindow: 200_000 });
	assert.equal(res.committed, false);
	assert.equal(res.messages, undefined);
});

test("fresh session without prior clock does not prune", () => {
	const msgs = makeConversation(10, 40_000);
	const state: PruneState = { lastTouchAt: 0, projections: new Map() };
	const res = pruneContext(msgs, state, { now: 10_000_000, contextWindow: 200_000 });
	assert.equal(res.committed, false);
	assert.equal(res.messages, undefined);
});

test("cold cache below 30% context usage skips pruning", () => {
	// 10 * 10k = 100k chars; charWindow = 200k * 4 = 800k -> 12.5% < 30%
	const msgs = makeConversation(10, 10_000);
	const state: PruneState = { lastTouchAt: 1_000, projections: new Map() };
	const res = pruneContext(msgs, state, { now: 1_000 + TTL_MS, contextWindow: 200_000 });
	assert.equal(res.committed, false);
	assert.equal(res.messages, undefined);
});

test("cold cache >= 30% and < 50% soft-trims old toolResults, backs up originals, protects last 3 assistant turns and images", () => {
	const dir = mkdtempSync(join(tmpdir(), "pi-prune-"));
	try {
		// 10 * 30k = 300k chars / 800k = 37.5% (soft-trim band); 7 eligible * ~27k = ~189k reclaimed >= 64k
		const msgs = makeConversation(10, 30_000, { withImageAt: 1 });
		const snapshot = structuredClone(msgs);
		const state: PruneState = { lastTouchAt: 1_000, projections: new Map() };
		const res = pruneContext(msgs, state, {
			now: 1_000 + TTL_MS,
			contextWindow: 200_000,
			saveOriginal: createDiskBackupSaver(dir),
		});

		assert.equal(res.committed, true);
		assert.equal(res.prunedCount, 10 - KEEP_LAST_ASSISTANT);
		assert.ok(res.reclaimedChars >= RECLAIM_MIN_CHARS);
		assert.deepEqual(msgs, snapshot, "raw messages are never mutated");

		const out = res.messages!;
		// call_1..call_7 soft-trimmed, call_8..call_10 untouched
		const call1 = out.find((m) => m.toolCallId === "call_1")!;
		const call1Text = textOf(call1);
		assert.ok(call1Text.startsWith("HEAD_1_"));
		assert.ok(call1Text.endsWith("_TAIL_1"));
		assert.ok(call1Text.includes("full output saved at"));
		assert.ok(call1Text.length < SOFT_TRIM_HEAD_CHARS + SOFT_TRIM_TAIL_CHARS + 300);

		// Image block inside call_1 is preserved untouched
		assert.ok(
			Array.isArray(call1.content) && call1.content.some((p) => p.type === "image" && p.data === "IMGDATA"),
			"image blocks stay untouched for pi-image-eviction.mts",
		);

		// Disk backup holds the full original text
		const backedUp = readFileSync(join(dir, "pruned", "call_1.txt"), "utf8");
		assert.equal(backedUp, textOf(msgs.find((m) => m.toolCallId === "call_1")!));

		// Last 3 assistant turns (call_8, call_9, call_10) stay full
		for (const id of ["call_8", "call_9", "call_10"]) {
			assert.equal(textOf(out.find((m) => m.toolCallId === id)!), textOf(msgs.find((m) => m.toolCallId === id)!));
		}
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
});

test("cold cache >= 50% hard-clears old toolResults and keeps last error line when isError is true", () => {
	// 12 * 50k = 600k chars / 800k = 75% (even after soft-trim -> let's push context > 50% after soft-trim)
	// Add 300k user prose + 10 * 30k = 600k; after soft-trim 7 tools -> ~411k / 800k = 51.4% >= 50%, remaining prunable >= 50k.
	const msgs = makeConversation(10, 30_000, { isErrorAt: 2 });
	msgs[0] = { role: "user", content: "P".repeat(300_000), timestamp: 1_000 };
	// Also add 20 smaller eligible tool results (2,500 chars each = 50,000 chars) so remaining prunable >= 50,000 after soft-trim
	const extra: Message[] = [];
	for (let k = 1; k <= 20; k++) {
		extra.push({ role: "assistant", content: [{ type: "toolCall", id: `small_${k}`, name: "bash" }], timestamp: 2_000 + k });
		extra.push(toolMsg(`small_${k}`, "S".repeat(2_500)));
	}
	msgs.splice(1, 0, ...extra);

	const state: PruneState = { lastTouchAt: 1_000, projections: new Map() };
	const res = pruneContext(msgs, state, {
		now: 1_000 + TTL_MS,
		contextWindow: 200_000,
		saveOriginal: (id) => `/pruned/${id}.txt`,
	});

	assert.equal(res.committed, true);
	const errOut = textOf(res.messages!.find((m) => m.toolCallId === "call_2")!);
	assert.ok(errOut.startsWith("[Old bash tool result cleared:"));
	assert.ok(errOut.includes("full output: /pruned/call_2.txt"));
	assert.ok(errOut.includes("last error line: fatal: permission denied on /tmp/foo"));
});

test("reclaim gate skips cold prune when reclaimed chars are below 64,000", () => {
	// Big user prose pushes context >= 30%, but only one 10k toolResult is eligible (~7k reclaim < 64k)
	const msgs = makeConversation(4, 10_000);
	msgs[0] = { role: "user", content: "U".repeat(300_000), timestamp: 1_000 };
	const state: PruneState = { lastTouchAt: 1_000, projections: new Map() };
	let savedCalls = 0;
	const res = pruneContext(msgs, state, {
		now: 1_000 + TTL_MS,
		contextWindow: 200_000,
		saveOriginal: () => {
			savedCalls++;
			return "/tmp/x";
		},
	});
	assert.equal(res.committed, false);
	assert.equal(savedCalls, 0, "does not touch disk when below reclaim gate");
});

test("protects bootstrap tool results before the first user message and the running turn", () => {
	const msgs: Message[] = [
		{ role: "assistant", content: [{ type: "toolCall", id: "boot_1", name: "read" }] },
		toolMsg("boot_1", "B".repeat(50_000), { toolName: "read" }),
		...makeConversation(8, 30_000),
		// Running turn tool call after the last user message
		{ role: "assistant", content: [{ type: "toolCall", id: "live_1", name: "bash" }] },
		toolMsg("live_1", "L".repeat(50_000)),
	];
	const state: PruneState = { lastTouchAt: 1_000, projections: new Map() };
	const res = pruneContext(msgs, state, { now: 1_000 + TTL_MS, contextWindow: 200_000 });
	assert.equal(res.committed, true);
	const out = res.messages!;
	assert.equal(textOf(out.find((m) => m.toolCallId === "boot_1")!).length, 50_000, "bootstrap untouched");
	assert.equal(textOf(out.find((m) => m.toolCallId === "live_1")!).length, 50_000, "running turn untouched");
});

test("fail-safe backup leaves a toolResult whole if saveOriginal throws", () => {
	const msgs = makeConversation(10, 30_000);
	const state: PruneState = { lastTouchAt: 1_000, projections: new Map() };
	const res = pruneContext(msgs, state, {
		now: 1_000 + TTL_MS,
		contextWindow: 200_000,
		saveOriginal: (id) => {
			if (id === "call_1") throw new Error("disk full");
			return `/pruned/${id}.txt`;
		},
	});
	assert.equal(res.committed, true);
	assert.equal(
		textOf(res.messages!.find((m) => m.toolCallId === "call_1")!),
		textOf(msgs.find((m) => m.toolCallId === "call_1")!),
		"call_1 stays whole when disk write fails",
	);
	assert.ok(textOf(res.messages!.find((m) => m.toolCallId === "call_2")!).includes("full output saved at /pruned/call_2.txt"));
});

test("persisted projections survive restart and replay byte-identically on subsequent warm turns", () => {
	const branch: BranchEntry[] = [{ type: "message", message: { role: "assistant", stopReason: "stop", timestamp: 1_000 } }];
	let clock = 1_000 + TTL_MS;

	function wireExtension() {
		const handlers = new Map<string, (...args: any[]) => any>();
		toolPruning(
			{
				on(event, handler) {
					handlers.set(event, handler);
				},
				appendEntry(customType, data) {
					branch.push({ type: "custom", customType, data });
				},
			},
			() => clock,
		);
		return handlers;
	}

	const ctx = {
		model: { contextWindow: 200_000 },
		sessionManager: {
			getSessionId: () => "cht_restart_test",
			getBranch: () => branch,
		},
	};

	const msgs = makeConversation(10, 30_000);
	const h1 = wireExtension();
	const first = h1.get("context")!({ messages: msgs }, ctx);
	assert.ok(first?.messages, "cold wake prunes");
	assert.equal(branch.filter((e) => e.customType === ENTRY_TYPE).length, 1, "persisted custom entry");

	// Simulate pi restart 60 seconds later (warm cache): new extension instance restores from branch
	clock += 60_000;
	const h2 = wireExtension();
	const nextMsgs = [...msgs, { role: "assistant", content: "ok" }, { role: "user", content: "follow-up" }];
	const second = h2.get("context")!({ messages: nextMsgs }, ctx);
	assert.ok(second?.messages, "replays projections after restart");
	assert.deepEqual(
		second.messages.slice(0, msgs.length),
		first.messages,
		"prefix is byte-identical across restart so prompt cache hits",
	);
	assert.equal(branch.filter((e) => e.customType === ENTRY_TYPE).length, 1, "no second entry written while warm");

	// Failed assistant message_end does not advance lastTouchAt; successful one does
	h2.get("message_end")!({ message: { role: "assistant", stopReason: "error", timestamp: clock + 500 } }, ctx);
	const restored = restoreStateFromBranch(branch);
	assert.equal(restored.lastTouchAt, 1_000 + TTL_MS);

	// session_compact clears active projections
	h2.get("session_compact")!({}, ctx);
	const afterCompact = h2.get("context")!({ messages: makeConversation(2, 1_000) }, ctx);
	assert.equal(afterCompact, undefined);
});
