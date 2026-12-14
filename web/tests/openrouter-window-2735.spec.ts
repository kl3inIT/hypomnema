import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Issue #2735: an OpenRouter model, a free one included, shows the window and largest output its own model list
// gives it. Against a fake client API; every name and number is made up.

const now = Date.now()
const iso = (ms: number) => new Date(ms).toISOString()

const models = ["acme/pickle-2:free", "acme/gherkin-4"]

async function serve(page: Page) {
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const json = (body: unknown) =>
      route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) })

    switch (`${request.method()} ${path}`) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /providers":
        return json({
          data: [
            {
              name: "openrouter",
              kind: "openrouter",
              models,
              hidden_models: [],
              free: true,
              free_models_only: true,
              source: "",
              updated_at: iso(now),
            },
          ],
        })
      case "GET /gateway/models":
        return json({
          data: models.map((m, i) => ({
            name: `openrouter/${m}`,
            targets: [{ provider: "openrouter", upstream_model: m }],
            updated_at: iso(now),
            hidden: false,
            free: i === 0,
            attributes: {
              context_window: { value: i === 0 ? 262_144 : 1_048_576, source: "openrouter" },
              max_output: { value: i === 0 ? 32_768 : 65_536, source: "openrouter" },
              input: { value: ["text"], source: "unknown" },
              reasoning: { source: "unknown" },
            },
          })),
        })
      case "GET /accounts":
        return json({ data: [] })
      case "GET /gateway/egress":
        return json({ providers: [{ provider: "openrouter", enabled: false }], nodes: [] })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })
}

for (const theme of ["light", "dark"] as const) {
  test(`a free OpenRouter model shows the window its list serves (${theme})`, async ({
    page,
    isMobile,
  }) => {
    await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    await serve(page)
    await page.goto("/settings/models")
    if (isMobile) await page.keyboard.press("Escape")
    await page.getByRole("link", { name: "OpenRouter", exact: true }).first().click()
    await expect(page.getByRole("heading", { name: "OpenRouter", level: 1 })).toBeVisible()

    const main = page.locator("main")
    await expect(main.getByText("262.1K context")).toBeVisible()
    await expect(main.getByText("32.8K out")).toBeVisible()
    await shot(page, `openrouter-window-${theme}`)
  })
}
