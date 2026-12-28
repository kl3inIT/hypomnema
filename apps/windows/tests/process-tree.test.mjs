import assert from "node:assert/strict";
import { test } from "node:test";
import { collectAppTree } from "./process-tree.mjs";

// created is a CIM CreationDate in .NET ticks, past what a double holds exactly.
const at = (n) => String(639000000000000000n + BigInt(n));
const proc = (pid, ppid, name, created) => ({ pid, ppid, name, profile: false, created: at(created) });

const ROOT = 100;
const app = proc(ROOT, 1, "hypomnema-desktop.exe", 10);
const webview = proc(200, ROOT, "msedgewebview2.exe", 20);
// Its parent exited before the app started; pid 732 is free for one of the app's processes to reuse (issue #2980).
const system = [proc(740, 732, "csrss.exe", 1), proc(836, 732, "wininit.exe", 2), proc(960, 836, "services.exe", 3)];
const reused = proc(732, 200, "msedgewebview2.exe", 30);

const pids = (tree) => [...tree.keys()].sort((a, b) => a - b);

test("a process older than the one that now holds its parent's pid is not a child", () => {
  const tree = collectAppTree([app, webview, reused, ...system], ROOT, null);
  assert.deepEqual(pids(tree), [ROOT, 200, 732]);
});

test("the same holds against a parent seen only in the previous poll", () => {
  const first = collectAppTree([app, webview, reused, ...system], ROOT, null);
  const tree = collectAppTree(system, ROOT, first);
  assert.deepEqual(pids(tree), []);
});

test("a child whose parent exited between polls stays tracked", () => {
  const first = collectAppTree([app, webview], ROOT, null);
  const late = proc(300, 200, "crashpad.exe", 40);
  assert.deepEqual(pids(collectAppTree([late], ROOT, first)), [300]);
});

test("the root's own children are matched against its creation, after it exited too", () => {
  const first = collectAppTree([app], ROOT, null);
  const older = proc(400, ROOT, "msedgewebview2.exe", 5);
  const late = proc(500, ROOT, "msedgewebview2.exe", 50);
  assert.deepEqual(pids(collectAppTree([older, late], ROOT, first, app.created)), [500]);
});
