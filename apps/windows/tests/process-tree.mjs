// Which processes of a snapshot (pid, ppid, name, profile, created) belong to the app the smoke test started.

const OWNED_DIRECT_CHILDREN = new Set(["msedgewebview2.exe", "hypomnema-node.exe"]);

// Windows keeps a dead parent's pid in ParentProcessId and reuses pids, so a parent's pid alone does not make a child:
// it must also be created no earlier than that parent, as psutil's Process.children() requires (issue #2980).
const notBefore = (proc, parentCreated) =>
  Boolean(proc.created && parentCreated) && BigInt(proc.created) >= BigInt(parentCreated);

// rootCreated outlives the root, which the polls after its exit no longer see.
export function collectAppTree(procs, rootPid, prevTree, rootCreated) {
  const tree = new Map();
  for (const proc of procs) {
    const known = prevTree?.get(proc.pid);
    if (
      (prevTree === null && proc.pid === rootPid) ||
      (known && known.created === proc.created) ||
      proc.profile ||
      proc.name.toLowerCase() === "hypomnema-node.exe"
    ) {
      tree.set(proc.pid, proc);
    }
  }
  // Walk descendants of tracked processes (including ones alive in the previous poll, so a grandchild whose parent
  // exited between polls stays tracked). Direct children of rootPid are filtered to owned runtime processes so an
  // external browser launched via ShellExecute (e.g. msedge.exe from the link-policy test) is not waited on.
  let added = true;
  while (added) {
    added = false;
    for (const proc of procs) {
      if (tree.has(proc.pid)) continue;
      if (proc.ppid === rootPid) {
        if (OWNED_DIRECT_CHILDREN.has(proc.name.toLowerCase()) && notBefore(proc, rootCreated ?? tree.get(rootPid)?.created)) {
          tree.set(proc.pid, proc);
          added = true;
        }
        continue;
      }
      const parent = tree.get(proc.ppid) ?? prevTree?.get(proc.ppid);
      if (parent && notBefore(proc, parent.created)) {
        tree.set(proc.pid, proc);
        added = true;
      }
    }
  }
  return tree;
}
