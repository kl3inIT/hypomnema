import type { GatewayModel, GatewayModelTarget, Provider } from "@/api/generated/types.gen"
import { modelName } from "@/lib/model-name"

import { providerDisplayName } from "./models-state"

// Settings -> Combos (issues #2052 and #2868): the models of the gateway's table, each served from its targets in
// order, as 9router-go's combo cards (combos/ComboCard.svelte) and OmniRoute's (dashboard/combos/) list them.

type ComboTarget = {
  target: GatewayModelTarget
  // stale says the provider's catalog is known and no longer offers the target's model.
  stale: boolean
}

export type ComboRow = { model: GatewayModel; targets: ComboTarget[]; stale: number }

export function targetKey(target: Pick<GatewayModelTarget, "provider" | "upstream_model">) {
  return `${target.provider}/${target.upstream_model}`
}

// A Catalog is what the gateway serves on its own, each subscription's or API provider's model under
// "<provider>/<model>" (GatewayModel.in_table false), by provider: what a combo's target is picked from.
export type Catalog = ReadonlyMap<string, ReadonlySet<string>>

export function catalogOf(models: GatewayModel[]): Catalog {
  const out = new Map<string, Set<string>>()
  for (const m of models) {
    const t = m.targets[0]
    if (m.in_table || !t) continue
    const own = out.get(t.provider) ?? new Set<string>()
    own.add(t.upstream_model)
    out.set(t.provider, own)
  }
  return out
}

// isStale is OmniRoute's rule (src/lib/combos/staleModelRefs.ts:33-41): a target is flagged only when its provider's
// catalog is authoritative and lacks the model. It fails open: a provider the catalog lists nothing of, or a catalog
// not read, flags nothing.
export function isStale(target: GatewayModelTarget, catalog: Catalog | undefined) {
  const own = catalog?.get(target.provider)
  if (!own || own.size === 0) return false
  return !own.has(target.upstream_model)
}

// comboRowsOf are the table's models by name, each target marked stale or not.
export function comboRowsOf(models: GatewayModel[], catalog: Catalog | undefined): ComboRow[] {
  return models
    .filter((m) => m.in_table)
    .map((model) => {
      const targets = model.targets.map((target) => ({ target, stale: isStale(target, catalog) }))
      return { model, targets, stale: targets.filter((t) => t.stale).length }
    })
    .toSorted((a, b) => a.model.name.localeCompare(b.model.name))
}

// matchesCombo keeps a row when every word typed is in its name or a target's provider/model.
export function matchesCombo(row: ComboRow, query: string) {
  const text = [row.model.name, ...row.targets.map((t) => targetKey(t.target))]
    .join(" ")
    .toLowerCase()
  return query
    .toLowerCase()
    .split(/\s+/)
    .filter(Boolean)
    .every((word) => text.includes(word))
}

type TargetOption = {
  key: string
  provider: string
  upstream: string
  name: string
}

export type TargetGroup = { provider: string; kind: string; title: string; options: TargetOption[] }

// targetGroups are the catalog's models under their provider, as 9router-go's CreateComboModal.svelte groups its
// model picker by provider.
export function targetGroups(models: GatewayModel[], providers: Provider[]): TargetGroup[] {
  const byName = new Map(providers.map((p) => [p.name, p] as const))
  const groups = new Map<string, TargetGroup>()

  for (const m of models) {
    const t = m.targets[0]
    if (m.in_table || !t) continue
    const provider = byName.get(t.provider)
    const group = groups.get(t.provider) ?? {
      provider: t.provider,
      kind: provider?.kind ?? "",
      title: provider ? providerDisplayName(provider) : t.provider,
      options: [],
    }
    group.options.push({
      key: targetKey(t),
      provider: t.provider,
      upstream: t.upstream_model,
      name: m.display_name ?? modelName(t.upstream_model),
    })
    groups.set(t.provider, group)
  }

  return [...groups.values()]
}

// moveTarget moves one target up (-1) or down (+1); a move past either end changes nothing.
export function moveTarget<T>(targets: T[], index: number, delta: -1 | 1): T[] {
  const to = index + delta
  if (index < 0 || index >= targets.length || to < 0 || to >= targets.length) return targets
  const out = [...targets]
  const [item] = out.splice(index, 1)
  out.splice(to, 0, item!)
  return out
}
