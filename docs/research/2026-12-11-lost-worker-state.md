# Worker lost, stop not proven: what Kubernetes and Buildkite do (issue #2576, item 6 replaced)

Owner decision 2026-12-11 (last comment on #2576): never end a Dispatch because its shim died.
On 2026-12-10 a shim died while 9,324 processes of its worker were still alive in the worker's
cgroup scope, and keeping the Dispatch was correct. Only a proven stop ends such a case: the scope
empty or gone, or killed through the verified-scope path (#1705, `hypomnema-node cleanup
kill-scope <dispatch>`). Item 6 instead surfaces the state: its own board state, the scope's live
process count, and one alert per Dispatch.

## Kubernetes

Clones read here: `kubernetes/kubernetes` at `b63bb47` (in `.tmp/k8s`, ignored), and
`buildkite/agent` at `347c4d1` (in `.tmp/bk-agent`, ignored). Line numbers are from those clones.

- **The pod phase `Unknown` exists but is deprecated and unset since 2015.**
  `staging/src/k8s.io/api/core/v1/types.go:3869-3873`: "PodUnknown means that for some reason the
  state of the pod could not be obtained, typically due to an error in communicating with the host
  of the pod. Deprecated: It isn't being set since 2015". The name negative space: a state for
  "the host cannot say" was needed, but the phase itself was abandoned in favour of conditions.
- **The node-lifecycle controller marks the node, not the pod.** When a node's Ready condition
  goes `ConditionUnknown`, the controller taints the node unreachable
  (`pkg/controller/nodelifecycle/node_lifecycle_controller.go:93` maps
  `NodeReady/ConditionUnknown` to `TaintNodeUnreachable`; `:818-828` swaps/adds the taint "Node is
  unresponsive"). No pod is deleted or failed by this controller: running pods keep their phase.
- **The kubelet reports a container it cannot locate as terminated with reason
  `ContainerStatusUnknown`.** `pkg/kubelet/container/runtime.go:320-326` defines
  `ContainerStateUnknown` and `ContainerReasonStatusUnknown` ("a container the status of the
  container cannot be determined"). `pkg/kubelet/kubelet_pods.go:2633-2656`: a container whose
  state is unknown *and whose previous status was running* becomes `Terminated` with that reason,
  exit code 137, message "The container could not be located when the pod was terminated" — a
  synthetic termination, written only because the kubelet is the authority that owns the runtime
  and it has looked. It never guesses this for a container it has not checked.
- **Force-deletion is narrow and explicit.** The pod GC controller
  (`pkg/controller/podgc/gc_controller.go`) garbage-collects *terminating* pods on nodes tainted
  `node.kubernetes.io/out-of-service` (`gcTerminating`, `:152-190`), and *orphaned* pods whose
  node no longer exists, after a quarantine (`gcOrphaned`, `:233-257`). `markFailedAndDeletePod`
  (`:346-361`) patches the pod to `Failed` and force-deletes it, with the comment that this is
  needed because an orphaned pod "would remain in the Running phase forever as there is no kubelet
  running to change the phase" — i.e. the force path exists for a host that is provably gone, not
  for a host that has merely gone silent. `isPodTerminated` (`:141-146`) still treats `Unknown`
  as not terminated.

From Kubernetes we take: **an "I cannot obtain the state" state that is not `running` and not a
failure; the host/node is marked and made ineligible, its workloads are not ended by the mark; and
a force-end happens only when the host is gone (node deleted/out-of-service), which is the
analogue of our proven stop** (reboot, or the verified scope empty/killed). We do not take the
kubelet's synthetic `Terminated`: our node is still alive and reporting, unlike a dead kubelet —
here the runtime *can* be asked, so there is no excuse to invent an exit (inference, ours).

## Buildkite agent

- **A container that stops reporting is `StateLost`, named "lost".**
  `kubernetes/runner.go:209-226`: a connected client last heard from longer ago than
  `ClientLostTimeout` is marked `StateLost` and the runner self-terminates; "This usually happens
  if k8s has OOM-killed the container". The state type is at `kubernetes/runner.go:462-467`
  (`StateNotYetConnected`, `StateConnected`, `StateExited`, `StateLost`).
- **The job then reports the unknown honestly, and takes no exit from it.**
  `agent/run_job.go:511-516`: if any client is in `StateLost`, the job log says "Unknown container
  exit status. One or more containers connected to the agent, but then stopped communicating
  without exiting normally. Perhaps the container was OOM-killed?" and records the job error
  `buildkite.kubernetes_container_lost`. `kubernetes/runner.go:266-268` gives a lost client the
  synthetic exit code -7 for the wait path. So the job is neither claimed succeeded nor silently
  dropped; the loss is named, attributed to the likely cause, and surfaced to the user. (The
  server-side job states `expired`/`lost` named in the task are not in this open-source agent
  clone; the agent-side contract above is what we can cite.)

From Buildkite we take: **the word "lost" for the state, the honest "unknown exit status" wording,
and surfacing it to the user as an event rather than hiding it under a reused status.** Buildkite
*gives up* on the job's exit status; we must not end the Dispatch, because only our stop-proof
(#1705) may end it — a lost report here is a display/alert state, never an end (inference, ours;
the difference is deliberate and is the point of the owner's 2026-12-11 decision).

## The name and wording we take

- State name: `worker_lost` — from Buildkite's `StateLost` ("lost") over Kubernetes' deprecated
  `Unknown` phase: a shim that is gone is a *lost worker*, not an unknown outcome (inference,
  ours). Board wording: "Worker lost, stop not proven" — the task's own words, and the stop-proof
  half is stated because that is what keeps the Dispatch open (#1705).
- It is a derived display state, not a new guarded status: the Dispatch stays in its lifecycle
  status (`running`/`stopping`/`stop_unknown`/...), and `worker_lost` with the scope's live
  process count is carried beside it, refreshed by the node's lease heartbeat. Nothing ends,
  fails or retries because of it. (Our inference: Kubernetes marks the node and keeps the pod's
  phase; Buildkite marks the client lost and reports the job's exit as unknown. Neither deletes
  the workload on the mark.)
- The alert goes once per Dispatch through the node-alert path the owner already reads
  (`tellNodeMark`/`tellDiskAlert`: main-chat line plus a Lark card), and is latched in the
  Dispatch row (`worker_lost_alerted_at`), so a control-plane restart cannot resend it. The
  alert names the node, the Dispatch and its Task, the live process count, and the exact
  verified-scope kill command. Nothing is killed automatically, ever.

References read as code, above with paths and lines. Inference is marked where it is ours.
