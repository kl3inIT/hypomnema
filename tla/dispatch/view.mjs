// The words of the chart for pstack's /statechart (cursor/plugins e58dd04): one label per state of the Dispatch as
// the owner sees it, and one per step as it happens. Issue #1464.
const status = {
  queued: "Waiting for a node",
  starting: "Accepted, start not seen",
  running: "Running",
  stopping: "Asked to stop",
  unknown: "Outcome unknown, Task blocked",
  stop_unknown: "Stop unknown, Task blocked",
  succeeded: "Result saved",
  canceled: "Canceled",
  expired: "Expired",
};

export const title = "One Dispatch: does a finished worker's result survive?";

export const state = (v) => {
  const cp = v.cp;
  let label = cp.st === "failed" ? `Runs again (${cp.outcome.replace("_", " ")})` : status[cp.st];
  if (v.h.done) label += ", worker finished";
  const kept = cp.outcome === "worker" || cp.task === "retry" || cp.task === "canceled";
  if (v.h.done && !kept && v.nd.row === "none") label += ", report dropped";
  return label;
};

export const group = (v) => {
  const kept = v.cp.outcome === "worker" || v.cp.task === "retry" || v.cp.task === "canceled";
  if (kept) return "kept";
  return v.h.done ? "finished" : "working";
};

export const colors = { kept: "teal", finished: "orange", working: "blue" };

const words = {
  NOffer: "the node takes the offer",
  CPReport: "the control plane answers a report",
  CPBeat: "a lease heartbeat is answered",
  NAckAccept: "the node starts the worker",
  NAckStarted: "the node hears its start was answered",
  NAckFinal: "the node forgets the Dispatch",
  NAckBeat: "the node reads the heartbeat's answer",
  NStopMsg: "the stop reaches the node",
  CPPushStop: "the control plane sends the stop",
  WCli: "the worker's CLI starts",
  NStarted: "the node reports the start",
  WFinish: "the worker calls finish",
  NEnded: "the node queues the final report",
  WStops: "the worker stops",
  LoopStop: "the loop guard stops the worker",
  OwnerCancel: "the owner cancels the Task",
  LeaseRunsOut: "the lease runs out",
  LeaseLapses: "the lease runs out [a fault]",
  ReapLease: "the reaper marks the outcome unknown",
  ReapStop: "the stop is not confirmed in time",
  Hello: "the node says hello",
  NDispose: "the node follows the hello's answer",
  NOpen: "the node replays its outbox",
  Disconnect: "the connection drops [a fault]",
  Done: "nothing more happens",
  NodeRestart: "the node restarts [a fault]",
};

export const step = (action) => words[action] ?? action;
