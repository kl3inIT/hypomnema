// A pi extension that blocks catastrophic deletions and destructive git commands before bash/powershell runs
// (issue #2338, refs #2212). Installed root-owned by coordinatorsync and given to every chat's pi by hypomnema-pi
// with --extension.
//
// From: kenryu42/cc-safety-net (src/hosts/pi/tool-call.ts:39-56 for pi's `tool_call` hook shape;
// src/core/rules/destructive.ts:25-31, 105-154, 225-270, 285-495 for the two core rule groups).
// Scope (owner, 2026-12-07):
// - Only inspects bash / powershell tool calls (never read / write / edit; avoids cc-safety-net #400, #402).
// - No secret/file-read rules (avoids #356); no noisy git rules like git config reads (#373) or normal checkout.
// - Respects single/double quotes when splitting segments so inline scripts like `node -e '...'` do not false-positive (#403).
import { isAbsolute, relative, resolve } from "node:path";

export type GuardResult = {
	ruleId: string;
	reason: string;
};

type Token = {
	raw: string;
	val: string;
	singleQuoted: boolean;
};

function splitSegments(s: string): string[] {
	const segs: string[] = [];
	let buf = "";
	let inSQ = false;
	let inDQ = false;
	let esc = false;

	const flush = () => {
		const t = buf.trim();
		if (t) segs.push(t);
		buf = "";
	};

	for (let i = 0; i < s.length; i++) {
		const c = s[i];
		if (esc) {
			buf += c;
			esc = false;
			continue;
		}
		if (inSQ) {
			if (c === "'") inSQ = false;
			buf += c;
			continue;
		}
		if (c === "\\" && !inDQ) {
			esc = true;
			buf += c;
			continue;
		}
		if (c === '"') {
			inDQ = !inDQ;
			buf += c;
			continue;
		}
		if (c === "'" && !inDQ) {
			inSQ = true;
			buf += c;
			continue;
		}
		if (!inDQ) {
			if (c === ";" || c === "\n") {
				flush();
				continue;
			}
			if (c === "|") {
				flush();
				if (s[i + 1] === "|") i++;
				continue;
			}
			if (c === "&" && s[i + 1] === "&") {
				flush();
				i++;
				continue;
			}
		}
		buf += c;
	}
	flush();
	return segs;
}

function tokenize(seg: string): Token[] {
	const out: Token[] = [];
	let raw = "";
	let val = "";
	let inSQ = false;
	let inDQ = false;
	let esc = false;
	let hasToken = false;
	let allSQ = true;

	const flush = () => {
		if (!hasToken) return;
		out.push({ raw, val, singleQuoted: allSQ });
		raw = "";
		val = "";
		hasToken = false;
		allSQ = true;
	};

	for (let i = 0; i < seg.length; i++) {
		const c = seg[i];
		if (esc) {
			raw += c;
			val += c;
			esc = false;
			hasToken = true;
			allSQ = false;
			continue;
		}
		if (inSQ) {
			raw += c;
			if (c === "'") inSQ = false;
			else val += c;
			hasToken = true;
			continue;
		}
		if (inDQ) {
			raw += c;
			if (c === "\\" && i + 1 < seg.length && (seg[i + 1] === '"' || seg[i + 1] === "\\" || seg[i + 1] === "$")) {
				i++;
				raw += seg[i];
				val += seg[i];
			} else if (c === '"') {
				inDQ = false;
			} else {
				val += c;
			}
			hasToken = true;
			allSQ = false;
			continue;
		}
		if (c === " " || c === "\t" || c === "\r") {
			flush();
		} else if (c === "'") {
			inSQ = true;
			raw += c;
			hasToken = true;
		} else if (c === '"') {
			inDQ = true;
			raw += c;
			hasToken = true;
			allSQ = false;
		} else if (c === "\\") {
			esc = true;
			raw += c;
			hasToken = true;
			allSQ = false;
		} else {
			raw += c;
			val += c;
			hasToken = true;
			allSQ = false;
		}
	}
	flush();
	return out;
}

function baseCmd(s: string): string {
	const noExe = s.toLowerCase().endsWith(".exe") ? s.slice(0, -4) : s;
	const slash = Math.max(noExe.lastIndexOf("/"), noExe.lastIndexOf("\\"));
	return (slash >= 0 ? noExe.slice(slash + 1) : noExe).toLowerCase();
}

function isEnvAssign(s: string): boolean {
	return /^[A-Za-z0-9_]+=/.test(s);
}

function isRootOrHomeTarget(v: string): boolean {
	const norm = v.replaceAll("\\", "/");
	const trimmed = norm.replace(/[/*]+$/, "");
	if (trimmed === "" || trimmed === "." || trimmed === ".." || trimmed === "~") return true;
	if (/^[A-Za-z]:$/.test(trimmed)) return true;
	const low = norm.toLowerCase();
	for (const h of ["~", "$home", "${home}", "$env:userprofile", "%userprofile%"]) {
		if (low === h || low.startsWith(`${h}/`)) return true;
	}
	return false;
}

function hasUnguardedDynamicVar(v: string): boolean {
	if (v.includes("$(") || v.includes("`")) return true;
	if (/%[^%]+%/.test(v)) return true;
	for (let i = 0; i < v.length; i++) {
		if (v[i] !== "$" || i + 1 >= v.length) continue;
		if (v[i + 1] === "{") {
			const end = v.indexOf("}", i + 2);
			if (end < 0) return true;
			const inner = v.slice(i + 2, end);
			if (!inner.includes(":?") && !inner.includes("?")) return true;
			i = end;
			continue;
		}
		if (/[A-Za-z_]/.test(v[i + 1])) return true;
	}
	return false;
}

function isTempPrefix(v: string): boolean {
	const norm = v.replaceAll("\\", "/").toLowerCase();
	for (const p of ["/tmp/", "/var/tmp/", "$tmpdir/", "${tmpdir}/", "$env:temp/", "$env:tmp/", "%temp%/", "%tmp%/"]) {
		if (norm.startsWith(p)) return true;
	}
	return false;
}

function isOutsideCwd(target: string, cwd: string): boolean {
	if (target.includes("$") || target.includes("%")) {
		const norm = target.replaceAll("\\", "/");
		return norm.startsWith("/") || norm.startsWith("../") || norm === "..";
	}
	const cleanCwd = resolve(cwd);
	const resolved = isAbsolute(target) || target.startsWith("/") ? resolve(target) : resolve(cleanCwd, target);
	const rel = relative(cleanCwd, resolved);
	return rel === ".." || rel.startsWith("../") || rel.startsWith("..\\");
}

function checkDeleteTarget(t: Token, cwd: string, force: boolean, prefix: string): GuardResult | undefined {
	const v = t.val.trim();
	if (!v) return undefined;
	if (isRootOrHomeTarget(v)) {
		return {
			ruleId: `${prefix}.root-or-home`,
			reason: `blocked by command guard (${prefix}.root-or-home): refusing recursive delete of "${v}"`,
		};
	}
	if (!t.singleQuoted && hasUnguardedDynamicVar(v) && !isTempPrefix(v)) {
		return {
			ruleId: `${prefix}.dynamic-target`,
			reason: `blocked by command guard (${prefix}.dynamic-target): refusing recursive delete with unguarded variable "${v}"; use a fixed path or "\${VAR:?}"`,
		};
	}
	if (force && cwd && !isTempPrefix(v) && isOutsideCwd(v, cwd)) {
		return {
			ruleId: `${prefix}.outside-cwd`,
			reason: `blocked by command guard (${prefix}.outside-cwd): refusing recursive force delete outside cwd ("${v}")`,
		};
	}
	return undefined;
}

function checkRM(args: Token[], cwd: string): GuardResult | undefined {
	let recursive = false;
	let force = false;
	let endOpts = false;
	const targets: Token[] = [];

	for (const a of args) {
		if (!endOpts && a.val === "--") {
			endOpts = true;
			continue;
		}
		if (!endOpts && a.val.startsWith("--")) {
			if (a.val === "--recursive") recursive = true;
			if (a.val === "--force") force = true;
			continue;
		}
		if (!endOpts && a.val.startsWith("-") && a.val.length > 1) {
			const low = a.val.toLowerCase();
			if (low === "-recurse") {
				recursive = true;
				continue;
			}
			if (low === "-force") {
				force = true;
				continue;
			}
			if (/[rR]/.test(a.val.slice(1))) recursive = true;
			if (a.val.slice(1).includes("f")) force = true;
			continue;
		}
		targets.push(a);
	}
	if (!recursive) return undefined;
	for (const t of targets) {
		const res = checkDeleteTarget(t, cwd, force, "rm");
		if (res) return res;
	}
	return undefined;
}

function checkPowerShellRemove(args: Token[], cwd: string): GuardResult | undefined {
	let recursive = false;
	let force = false;
	const targets: Token[] = [];

	for (let i = 0; i < args.length; i++) {
		const low = args[i].val.toLowerCase();
		if (low === "-recurse" || low === "-r") recursive = true;
		else if (low === "-force" || low === "-fo") force = true;
		else if ((low === "-path" || low === "-literalpath") && i + 1 < args.length) {
			i++;
			targets.push(args[i]);
		} else if (!low.startsWith("-")) {
			targets.push(args[i]);
		}
	}
	if (!recursive) return undefined;
	for (const t of targets) {
		const res = checkDeleteTarget(t, cwd, force, "powershell.remove-item");
		if (res) return res;
	}
	return undefined;
}

function checkGit(args: Token[]): GuardResult | undefined {
	let i = 0;
	while (i < args.length) {
		const v = args[i].val;
		if (v === "-c" && i + 1 < args.length) {
			if (args[i + 1].val.toLowerCase().startsWith("alias.")) {
				return {
					ruleId: "git.alias-config",
					reason: "blocked by command guard (git.alias-config): inline git aliases (`git -c alias.*`) are blocked",
				};
			}
			i += 2;
			continue;
		}
		if (v.toLowerCase().startsWith("-calias.")) {
			return {
				ruleId: "git.alias-config",
				reason: "blocked by command guard (git.alias-config): inline git aliases (`git -c alias.*`) are blocked",
			};
		}
		if (v === "-C" || v === "--git-dir" || v === "--work-tree") {
			i += 2;
			continue;
		}
		if (v.startsWith("-")) {
			i++;
			continue;
		}
		break;
	}
	if (i >= args.length) return undefined;
	const sub = args[i].val;
	const rest = args.slice(i + 1);
	if (sub === "push") {
		for (const a of rest) {
			if (a.val === "-f" || a.val === "--force") {
				return {
					ruleId: "git.push-force",
					reason: "blocked by command guard (git.push-force): `git push --force` is blocked; use normal push or ask the owner",
				};
			}
			if (a.val === "--delete" || a.val === "-d" || a.val === "--mirror") {
				return {
					ruleId: "git.push-delete",
					reason: `blocked by command guard (git.push-delete): \`git push ${a.val}\` is blocked`,
				};
			}
		}
	} else if (sub === "reset") {
		for (const a of rest) {
			if (a.val === "--hard") {
				return {
					ruleId: "git.reset-hard",
					reason: "blocked by command guard (git.reset-hard): `git reset --hard` discards uncommitted changes",
				};
			}
		}
	} else if (sub === "clean") {
		for (const a of rest) {
			if (a.val === "--force" || (a.val.startsWith("-") && !a.val.startsWith("--") && a.val.includes("f"))) {
				return {
					ruleId: "git.clean-force",
					reason: "blocked by command guard (git.clean-force): `git clean -f` permanently deletes untracked files",
				};
			}
		}
	}
	return undefined;
}

function checkSegment(tokens: Token[], cwd: string): GuardResult | undefined {
	let idx = 0;
	while (idx < tokens.length) {
		const t = tokens[idx].val;
		if (isEnvAssign(t)) {
			idx++;
			continue;
		}
		const low = baseCmd(t);
		if (low === "sudo" || low === "env" || low === "command" || low === "nohup" || low === "time") {
			idx++;
			while (idx < tokens.length && tokens[idx].val.startsWith("-")) idx++;
			continue;
		}
		break;
	}
	if (idx >= tokens.length) return undefined;
	const cmd = baseCmd(tokens[idx].val);
	const args = tokens.slice(idx + 1);

	if (cmd === "rm") return checkRM(args, cwd);
	if (cmd === "remove-item" || cmd === "ri" || cmd === "del" || cmd === "erase") return checkPowerShellRemove(args, cwd);
	if (cmd === "find") {
		for (let i = 0; i < args.length; i++) {
			if (args[i].val === "-delete") {
				return { ruleId: "find.delete", reason: "blocked by command guard (find.delete): `find -delete` is blocked" };
			}
			if ((args[i].val === "-exec" || args[i].val === "-execdir") && i + 1 < args.length && baseCmd(args[i + 1].val) === "rm") {
				for (const sub of args.slice(i + 2)) {
					if (sub.val === ";" || sub.val === "+") break;
					if (sub.val.startsWith("-") && (/[rR]/.test(sub.val) || sub.val === "--recursive")) {
						return { ruleId: "find.exec-rm-rf", reason: "blocked by command guard (find.exec-rm-rf): `find -exec rm -r` is blocked" };
					}
				}
			}
		}
		return undefined;
	}
	if (cmd === "xargs") {
		for (let i = 0; i < args.length; i++) {
			if (args[i].val.startsWith("-")) continue;
			if (baseCmd(args[i].val) === "rm") {
				let rec = false;
				let force = false;
				for (const sub of args.slice(i + 1)) {
					if (sub.val.startsWith("-")) {
						if (/[rR]/.test(sub.val) || sub.val === "--recursive") rec = true;
						if (sub.val.includes("f") || sub.val === "--force") force = true;
					}
				}
				if (rec && force) {
					return { ruleId: "xargs.rm-rf", reason: "blocked by command guard (xargs.rm-rf): `xargs rm -rf` is blocked" };
				}
			}
			break;
		}
		return undefined;
	}
	if (cmd === "rsync") {
		for (const a of args) {
			if (a.val === "--delete" || a.val.startsWith("--delete-")) {
				return { ruleId: "rsync.delete", reason: "blocked by command guard (rsync.delete): `rsync --delete` is blocked" };
			}
		}
		return undefined;
	}
	if (cmd === "dd") {
		for (const a of args) {
			if (a.val.startsWith("of=/dev/")) {
				return { ruleId: "dd.device-write", reason: "blocked by command guard (dd.device-write): writing to a block device is blocked" };
			}
		}
		return undefined;
	}
	if (cmd.startsWith("mkfs")) {
		return { ruleId: "disk.mkfs", reason: "blocked by command guard (disk.mkfs): formatting a filesystem is not allowed" };
	}
	if (cmd === "git") return checkGit(args);
	return undefined;
}

export function checkCommand(command: string, cwd: string): GuardResult | undefined {
	if (!command || !command.trim()) return undefined;
	for (const seg of splitSegments(command)) {
		const tokens = tokenize(seg);
		if (tokens.length === 0) continue;
		const res = checkSegment(tokens, cwd);
		if (res) return res;
	}
	return undefined;
}

type PiToolCallEvent = {
	toolName?: string;
	input?: Record<string, unknown>;
};

type Pi = {
	on(
		event: "tool_call",
		handler: (event: PiToolCallEvent, ctx: { cwd?: string }) => { block: true; reason: string } | undefined,
	): unknown;
};

export default function commandGuard(pi: Pi): void {
	pi.on("tool_call", (event, ctx) => {
		const name = (event.toolName ?? "").toLowerCase();
		if (name !== "bash" && name !== "powershell") return undefined;
		const cmd = typeof event.input?.command === "string" ? event.input.command : "";
		if (!cmd) return undefined;
		const res = checkCommand(cmd, ctx.cwd ?? "");
		if (!res) return undefined;
		process.stderr.write(
			JSON.stringify({ event: "coordinator.tool_blocked", tool: event.toolName, rule_id: res.ruleId, command: cmd }) + "\n",
		);
		return { block: true, reason: res.reason };
	});
}
