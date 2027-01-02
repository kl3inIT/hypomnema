import { describe, expect, it } from "vitest"

import { tokensHint } from "./gateway-models-state"
import { providerKind, runtimeKind } from "./usage-state"

describe("Google AI Ultra models UI state", () => {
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
