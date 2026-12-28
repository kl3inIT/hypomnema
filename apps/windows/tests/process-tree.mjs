// Which processes of a snapshot (pid, ppid, name, profile, created) belong to the app the smoke test started.

const OWNED_DIRECT_CHILDREN = new Set(["msedgewebview2.exe", "hypomnema-node.exe"]);

export function collectAppTree(procs, rootPid, prevTree) {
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
        if (OWNED_DIRECT_CHILDREN.has(proc.name.toLowerCase())) {
          tree.set(proc.pid, proc);
          added = true;
        }
        continue;
      }
      if (tree.has(proc.ppid) || prevTree?.has(proc.ppid)) {
        tree.set(proc.pid, proc);
        added = true;
      }
    }
  }
  return tree;
}
