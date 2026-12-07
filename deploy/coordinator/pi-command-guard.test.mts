// Tests of pi-command-guard.mts (issue #2338): `node --test deploy/coordinator/pi-command-guard.test.mts`.
import assert from "node:assert/strict";
import { test } from "node:test";

import commandGuard, { checkCommand } from "./pi-command-guard.mts";

const CWD = "/home/coordinator/work";

test("blocks issue #2212 unset-variable rm -rf and root/home/outside-cwd deletes", () => {
	assert.equal(checkCommand("rm -rf $UI_CHECK/*; echo done", CWD)?.ruleId, "rm.dynamic-target");
	assert.equal(checkCommand("rm -rf /", CWD)?.ruleId, "rm.root-or-home");
	assert.equal(checkCommand("rm -rf ~/notes", CWD)?.ruleId, "rm.root-or-home");
	assert.equal(checkCommand("rm -rf ../other", CWD)?.ruleId, "rm.outside-cwd");
	assert.equal(checkCommand("Remove-Item -Recurse -Force $dir\\*", CWD)?.ruleId, "powershell.remove-item.dynamic-target");
});

test("allows safe deletes inside cwd, /tmp, $TMPDIR, and guarded ${VAR:?}", () => {
	assert.equal(checkCommand("rm -rf dist/tmp", CWD), undefined);
	assert.equal(checkCommand("rm -rf /tmp/scratch-1", CWD), undefined);
	assert.equal(checkCommand('rm -rf "$TMPDIR/work"', CWD), undefined);
	assert.equal(checkCommand('rm -rf "${UI_CHECK:?}/sub"', CWD), undefined);
});

test("blocks indirect bulk deletes and destructive git", () => {
	assert.equal(checkCommand("find . -name '*.tmp' -delete", CWD)?.ruleId, "find.delete");
	assert.equal(checkCommand("ls | xargs rm -rf", CWD)?.ruleId, "xargs.rm-rf");
	assert.equal(checkCommand("rsync -a --delete a/ b/", CWD)?.ruleId, "rsync.delete");
	assert.equal(checkCommand("git push --force origin main", CWD)?.ruleId, "git.push-force");
	assert.equal(checkCommand("git reset --hard HEAD~1", CWD)?.ruleId, "git.reset-hard");
	assert.equal(checkCommand("git clean -fd", CWD)?.ruleId, "git.clean-force");
	assert.equal(checkCommand("git -c alias.wipe='!rm -rf /' wipe", CWD)?.ruleId, "git.alias-config");
});

test("does not false-positive on normal git, quoted scripts, or .env reads", () => {
	assert.equal(checkCommand("git config --global user.name", CWD), undefined);
	assert.equal(checkCommand("git checkout -b feat/test", CWD), undefined);
	assert.equal(checkCommand("git push -u origin feat/test", CWD), undefined);
	assert.equal(checkCommand("node -e 'console.log(`rm -rf /`)'", CWD), undefined);
	assert.equal(checkCommand("cat .env", CWD), undefined);
});

test("pi extension hooks only bash/powershell and blocks destructive calls", () => {
	let handler: any;
	commandGuard({
		on(event, fn) {
			assert.equal(event, "tool_call");
			handler = fn;
		},
	});

	assert.equal(handler({ toolName: "read", input: { path: ".env" } }, { cwd: CWD }), undefined);
	assert.equal(handler({ toolName: "bash", input: { command: "git status" } }, { cwd: CWD }), undefined);

	const blocked = handler({ toolName: "bash", input: { command: "rm -rf $EMPTY/*" } }, { cwd: CWD });
	assert.equal(blocked?.block, true);
	assert.ok(blocked?.reason.includes("rm.dynamic-target"));
});
