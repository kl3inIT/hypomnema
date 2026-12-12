import type { Node } from "@/api/generated/types.gen"

// What the Machines page says about a node, worked out from GET /nodes.

export type MachineState =
  | "online"
  | "drained"
  | "starts_failing"
  | "offline"
  | "creating"
  | "create_failed"
  | "removing"
  | "remove_failed"
  | "stopping"
  | "stopped"
  | "starting"

// What a provider's machine is doing, when that says more than its connection: being created, not created, being
// destroyed, or not destroyed yet.
const providerStates: Partial<Record<NonNullable<Node["machine"]>["state"], MachineState>> = {
  provisioning: "creating",
  provision_failed: "create_failed",
  deleting: "removing",
  delete_failed: "remove_failed",
}

// machineState: a provider's machine that is not ready says where it is; otherwise a connected node takes work
// (online), was drained by the owner, or was marked unavailable because its Dispatches expired or its workers failed
// to start (issue #2261), and a node that is not connected is offline whatever its status.
export function machineState(node: Node): MachineState {
  const provider = node.machine && providerStates[node.machine.state]
  if (provider) return provider
  // A ready machine that is not on says so: its node takes no work and is offline because of it, whatever its status.
  if (node.machine?.power) return node.machine.power

  if (!node.connected) return "offline"

  if (node.status === "drained") return "drained"

  return node.unavailable_at ? "starts_failing" : "online"
}

export const stateNames: Record<MachineState, string> = {
  online: "Online",
  drained: "Drained",
  starts_failing: "Starts failing",
  offline: "Offline",
  creating: "Creating",
  create_failed: "Not created",
  removing: "Removing",
  remove_failed: "Not removed",
  stopping: "Stopping",
  stopped: "Stopped",
  starting: "Starting",
}

// machineNote is what the page says in place of measurements for a provider's machine that is not ready: what is
// happening and what the owner can do. Undefined for a machine that is ready, or the owner's own.
export function machineNote(node: Node) {
  switch (machineState(node)) {
    case "creating":
      return "It installs the node itself and comes online about five minutes after it was asked for."
    case "create_failed":
      return "Nothing runs for it. Remove it, then add it again."
    case "removing":
      return "Its machine is being destroyed at the provider."
    case "remove_failed":
      return "Its machine may still run and cost money. Destroying it is tried again until it works."
    case "stopping":
      return "Its machine is being turned off."
    case "stopped":
      return "Its machine is off and takes no work. The provider bills for its disk, not for the machine. Everything on it is kept."
    case "starting":
      return "Its machine is being turned on and comes online in about a minute."
    default:
      return undefined
  }
}

// noTerminal is why a machine's terminal cannot be opened now, or undefined when it can: the machine must be
// connected, and its node must have said that it opens one.
export function noTerminal(node: Node) {
  if (!node.connected) return "The machine is not connected."
  if (!node.terminal) {
    return "Its node does not offer a terminal: its configuration turned it off, or its system has none."
  }

  return undefined
}

// tempIsolationOff is why a node's workers do not get their temp directory as /tmp (issue #895): what they write
// there stays after their Task. Undefined when they do, or when the node's version does not say.
export function tempIsolationOff(node: Node) {
  const isolation = node.temp_isolation
  if (!isolation || isolation.on || tempViaTmpdir(node)) return undefined

  return isolation.reason || "No reason given."
}

// tempViaTmpdir says a macOS node's workers keep their temp through TMPDIR, their Dispatch's own directory, while /tmp
// is shared: macOS has no mount namespace to remap it, and Codex and Claude Code isolate temp the same way (issue #2667).
export function tempViaTmpdir(node: Node) {
  return node.temp_isolation?.on === false && node.system?.os === "darwin"
}

// memoryNotLimited is why a node's workers run without a memory ceiling (issue #1313): together they may take all
// the machine's memory. Undefined when they run under it, or when the node's version does not say.
export function memoryNotLimited(node: Node) {
  const limit = node.memory_limit
  if (!limit || limit.on) return undefined

  return limit.reason || "No reason given."
}

// machineProblem is why a provider's machine was not created, destroyed, stopped or started, in the provider's
// words.
export function machineProblem(node: Node) {
  const state = machineState(node)

  return ["create_failed", "remove_failed", "stopping", "starting"].includes(state)
    ? node.machine?.error
    : undefined
}

// percent is used of total as 0 to 100, or undefined when either is unknown.
export function percent(used: number | undefined, total: number | undefined) {
  if (used === undefined || !total) return undefined

  return Math.min(100, (100 * used) / total)
}

export const memoryPercent = (node: Node) =>
  percent(node.stats?.memory_used_bytes, node.system?.memory_bytes)

export const diskPercent = (node: Node) =>
  percent(node.stats?.disk_used_bytes, node.system?.disk_bytes)

// loadPercent is the one-minute load against the machine's CPUs, which colours the load's dot as Beszel does.
export function loadPercent(node: Node) {
  if (!node.stats) return undefined

  return (100 * node.stats.load1) / (node.system?.cpus || 1)
}

// gpuTitle names a GPU and what it draws: "NVIDIA RTX 4090 · 312 W".
export function gpuTitle(gpu: { name: string; power_watts?: number }) {
  return gpu.power_watts === undefined ? gpu.name : `${gpu.name} · ${Math.round(gpu.power_watts)} W`
}

// gib writes bytes as "12.4 GiB".
export function gib(bytes: number) {
  return `${(bytes / 2 ** 30).toFixed(1)} GiB`
}

// amountOf is how much is used of how much in GiB, the unit once, as Coder's `coder stat mem` reads it: "12.4 / 31
// GiB"; a whole number drops its ".0", and from 100 GiB no decimal is shown.
export function amountOf(used: number | undefined, total: number | undefined) {
  if (used === undefined || !total) return undefined

  const short = (bytes: number) => {
    const value = bytes / 2 ** 30

    return value >= 100 ? Math.round(value).toString() : value.toFixed(1).replace(/\.0$/, "")
  }

  return `${short(used)} / ${short(total)} GiB`
}

// usedOfTotal is a meter's title: "12.4 GiB of 31.3 GiB".
export function usedOfTotal(used: number | undefined, total: number | undefined) {
  if (used === undefined || !total) return undefined

  return `${gib(used)} of ${gib(total)}`
}

// The states the View menu filters by, as Beszel's Status group offers Up, Down and Paused
// (systems-table.tsx), plus Starts failing for connected nodes marked unavailable (issue #2374); a machine in
// another state, being created or removed, shows under All machines only.
export const filterStates = ["online", "drained", "starts_failing", "offline"] as const

export type FilterState = (typeof filterStates)[number]

// statusChoices are the View menu's Status group with each state's count: "Online (3)".
export function statusChoices(nodes: Node[]) {
  return [
    { value: "all", label: "All machines" },
    ...filterStates.map((state) => ({
      value: state,
      label: `${stateNames[state]} (${nodes.filter((n) => machineState(n) === state).length})`,
    })),
  ]
}

// withStatus is the machines the View menu's choice lets through.
export function withStatus(nodes: Node[], status: FilterState | "all") {
  return status === "all" ? nodes : nodes.filter((n) => machineState(n) === status)
}
