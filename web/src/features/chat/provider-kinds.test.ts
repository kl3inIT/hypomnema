import { readFileSync } from "node:fs"
import { resolve } from "node:path"
import { describe, expect, it } from "vitest"

import type { Model } from "@/api/generated/types.gen"
import { gatewayModels } from "@/features/bots/bots-state"

import { piModels } from "./chat-model-state"

// Reads the server's provider kind definitions directly so adding a kind in Go fails here until the web
// pickers match (issue #2648).
function readServerProviderKinds() {
  const source = readFileSync(
    resolve(
      import.meta.dirname,
      "../../../../internal/controlplane/orchestration/profilestore/providers.go",
    ),
    "utf8",
  )

  const constants = new Map<string, string>()
  for (const match of source.matchAll(/\b(Provider[A-Za-z0-9]+)\s*=\s*"([^"]+)"/g)) {
    constants.set(match[1]!, match[2]!)
  }

  const resolveIdentifiers = (block: string) => {
    const names = [...block.matchAll(/\bProvider[A-Za-z0-9]+\b/g)].map((m) => m[0])
    expect(names.length).toBeGreaterThan(0)
    return names.map((name) => {
      const value = constants.get(name)
      expect(value, `constant ${name} in providers.go`).toBeDefined()
      return value!
    })
  }

  const subMatch = /var\s+subscriptionKinds\s*=\s*\[\]string\{([\s\S]*?)\}/.exec(source)
  expect(subMatch, "subscriptionKinds in providers.go").not.toBeNull()
  const subscriptionKinds = resolveIdentifiers(subMatch![1]!)

  const gatewayKinds = [constants.get("ProviderModelGateway")!, ...subscriptionKinds]

  const piMatch = /"pi":\s*append\(\[\]string\{([\s\S]*?)\},\s*gatewayKinds\.\.\.\)/.exec(source)
  expect(piMatch, 'runtimeProviders["pi"] in providers.go').not.toBeNull()
  const piKinds = [...resolveIdentifiers(piMatch![1]!), ...gatewayKinds]

  return {
    allKinds: [...constants.values()],
    gatewayKinds,
    piKinds,
  }
}

describe("web provider-kind filters match profilestore/providers.go (#2648)", () => {
  const { allKinds, gatewayKinds, piKinds } = readServerProviderKinds()
  const sampleModels: Model[] = [
    ...allKinds.map((kind) => ({
      provider: `p-${kind}`,
      name: `m-${kind}`,
      kind,
      hidden: false,
    })),
    { provider: "p-unknown", name: "m-unknown", kind: "unknown_kind", hidden: false },
  ]

  it("piModels accepts every kind in runtimeProviders['pi'] and excludes unknown kinds", () => {
    const accepted = piModels(sampleModels).map((m) => m.kind)
    expect(accepted.toSorted()).toEqual(piKinds.toSorted())
  })

  it("gatewayModels accepts every kind in ThroughGateway and excludes direct API kinds", () => {
    const accepted = gatewayModels(sampleModels).map((m) => m.kind)
    expect(accepted.toSorted()).toEqual(gatewayKinds.toSorted())
  })
})
