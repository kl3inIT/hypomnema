import { describe, expect, it } from "vitest"

import type { Account, Provider } from "@/api/generated/types.gen"

import { tokensHint } from "./gateway-models-state"
import { providerDisplayName, subscriptionsOf } from "./models-state"
import { providerKind, runtimeKind } from "./usage-state"

describe("Google AI Ultra models UI state", () => {
  it("joins google_ai_ultra_subscription provider with google-ai-ultra accounts", () => {
    const provider: Provider = {
      name: "google-ai-ultra-subscription",
      kind: "google_ai_ultra_subscription",
      models: ["gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon", "gemini-3.5-flash-lite"],
      hidden_models: [],
      free: false,
      source: "",
      updated_at: "2026-12-10T00:00:00Z",
    }
    const account: Account = {
      id: "acct_ultra_1",
      runtime: "google-ai-ultra",
      label: "ultra@example.com",
      status: "active",
      position: 0,
      sign_in: "active",
      created_at: "2026-12-10T00:00:00Z",
    }

    const subs = subscriptionsOf([provider], [account])
    expect(subs).toHaveLength(1)
    expect(subs[0]?.name).toBe("Google AI Ultra")
    expect(subs[0]?.account).toBe("Google AI Ultra plan")
    expect(subs[0]?.runtime).toBe("google-ai-ultra")
    expect(subs[0]?.accounts).toEqual([account])
    expect(providerDisplayName(provider)).toBe("Google AI Ultra")
  })

  it("maps google-ai-ultra runtime and provider names to google_ai_ultra_subscription", () => {
    expect(runtimeKind("google-ai-ultra")).toBe("google_ai_ultra_subscription")
    expect(providerKind("google-ai-ultra-subscription")).toBe("google_ai_ultra_subscription")
  })

  it("explains google_ai_ultra token source hints", () => {
    const hint = tokensHint({ source: "google_ai_ultra", value: 400_000 }, 128_000)
    expect(hint.description).toContain("Google AI Ultra's fixed catalog")
  })

  it("names OpenRouter's model list as the source of a served window", () => {
    const hint = tokensHint(
      { source: "openrouter", value: 262_144, models_dev: undefined },
      128_000,
    )
    expect(hint.description).toContain("From OpenRouter's model list")
  })
})
