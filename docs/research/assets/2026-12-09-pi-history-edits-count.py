#!/usr/bin/env python3
"""Read-only count of history edits in pi session files (#945): per model, the prunes, compactions and prompt changes
seen, and what the Messages API reported on the next response (pi 1.8.0 keeps non-empty input_transformations as an
anthropic_input_transformations diagnostic on the assistant message). Prints counts and a hash of each file path only.
usage: python3 -I 2026-12-09-pi-history-edits-count.py <sessions dir> [days=30]"""
import json, os, sys, time, hashlib, statistics, collections

root = sys.argv[1]; days = int(sys.argv[2]) if len(sys.argv) > 2 else 30
since = (time.time() - days * 86400) * 1000
EDIT = {"compaction": "compaction", "hypomnema:cache-ttl-prune": "prune"}
tot = collections.defaultdict(collections.Counter)   # model -> counter
convs = []

def ts(e):
    t = e.get("timestamp")
    if isinstance(t, (int, float)): return t
    try: return time.mktime(time.strptime(t[:19], "%Y-%m-%dT%H:%M:%S")) * 1000
    except Exception: return 0

for dp, _, fs in os.walk(root):
    for f in fs:
        if not f.endswith(".jsonl"): continue
        path = os.path.join(dp, f)
        try: lines = open(path, encoding="utf-8").read().splitlines()
        except OSError: continue
        conv = collections.Counter(); pending = None; prev_drops = 0; outs = collections.defaultdict(list); after = []
        first_break = None; turn = 0; seen_system = 0
        for l in lines:
            try: e = json.loads(l)
            except ValueError: continue
            if ts(e) < since: continue
            kind = EDIT.get(e.get("type")) or EDIT.get(e.get("customType") or "")
            if kind:
                conv[kind] += 1; pending = kind; continue
            if e.get("type") == "model_change": pending = pending or "model_change"; continue
            m = e.get("message") or {}
            if e.get("type") == "message" and m.get("role") == "system":
                seen_system += 1
                if seen_system > 1: conv["prompt_change"] += 1; pending = pending or "prompt_change"
                continue
            if e.get("type") != "message" or m.get("role") != "assistant": continue
            turn += 1
            model = m.get("model", "?"); c = tot[model]
            c["assistant_messages"] += 1
            c["thinking_blocks"] += sum(1 for b in m.get("content") or [] if b.get("type") == "thinking")
            tr = [t for d in m.get("diagnostics") or [] if d.get("type") == "anthropic_input_transformations"
                  for t in (d.get("details") or {}).get("transformations") or []]
            drops = sum(1 for t in tr if t.get("type") == "thinking_dropped" and t.get("reason") == "prefix_binding_mismatch")
            allowed = sum(1 for t in tr if t.get("type") == "thinking_mismatch_allowed")
            model_drops = sum(1 for t in tr if t.get("reason") == "model_binding_mismatch")
            err = m.get("stopReason") == "error"
            emsg = (m.get("errorMessage") or "").lower()
            sigerr = err and any(w in emsg for w in ("signature", "thinking", "reasoning_content", "reasoning"))
            out = (m.get("usage") or {}).get("output") or 0
            c["responses_with_drop_entries"] += drops > 0
            c["mismatch_allowed_entries"] += allowed; c["model_binding_drops"] += model_drops
            c["errors"] += err; c["thinking_errors"] += sigerr
            new = max(0, drops - prev_drops) if not pending == "compaction" else drops
            if new and first_break is None: first_break = turn
            if pending:
                c["after_" + pending] += 1
                c["after_%s_new_dropped_blocks" % pending] += new
                c["after_%s_with_drop" % pending] += new > 0
                c["after_%s_failed" % pending] += err
                c["after_%s_thinking_error" % pending] += sigerr
                after.append((model, pending, out)); pending = None
            else:
                c["new_dropped_blocks_other_cause"] += new
                outs[model].append(out)
            prev_drops = drops
        for model, kind, out in after:
            base = outs.get(model) or [0]
            tot[model]["after_%s_output_over_2x_median" % kind] += out > 2 * statistics.median(base)
        if sum(conv.values()) or turn:
            convs.append((hashlib.sha256(path.encode()).hexdigest()[:8], turn, conv["prune"], conv["compaction"], conv["prompt_change"], first_break))

print("model\t" + "\t".join(sorted({k for c in tot.values() for k in c})))
keys = sorted({k for c in tot.values() for k in c})
for model, c in sorted(tot.items()): print(model + "\t" + "\t".join(str(c[k]) for k in keys))
print("\nconversations: %d; with a prune: %d; with a compaction: %d; with a prefix drop: %d"
      % (len(convs), sum(1 for c in convs if c[2]), sum(1 for c in convs if c[3]), sum(1 for c in convs if c[5])))
print("conv\tassistant_turns\tprunes\tcompactions\tprompt_changes\tfirst_break_turn")
for c in sorted(convs, key=lambda c: -c[1])[:60]: print("\t".join(str(x) for x in c))
