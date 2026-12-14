import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"
import type { Account } from "../src/api/generated/types.gen.js"

// Issue #2533: a Google AI Ultra plan signs in with Google's Unpaid Services terms notice shown before the link,
// and its account shows the one monthly allowance its models share, where the other subscriptions show their
// limits. On a phone and a computer, against a fake client API; every name and number is made up.

const now = Date.now()
const iso = (ms: number) => new Date(ms).toISOString()

const notice =
  "Requests on the Google AI Ultra plan follow Google's Unpaid Services terms: Google may log and review prompts and responses."
const termsUrl = "https://ai.google.dev/gemini-api/terms#unpaid-services"

const ultraModels = [
  "gemini-4-hydrogen",
  "gemini-4-neon",
  "gemini-4-carbon",
  "gemini-3.5-flash-lite",
]

// Each model's efforts as the catalog lists them (modelgateway/google_ai_ultra_adapter.go googleAIUltraCatalog).
const ultraEfforts: Record<string, string[]> = {
  "gemini-4-hydrogen": ["low", "medium", "high", "xhigh"],
  "gemini-4-neon": ["low", "medium", "high", "xhigh"],
  "gemini-4-carbon": ["low", "medium", "high"],
  "gemini-3.5-flash-lite": ["minimal", "low", "medium", "high"],
}

const ultraAccount: Account = {
  id: "acc_ultra",
  runtime: "google-ai-ultra",
  label: "ultra@example.com",
  status: "active",
  position: 1,
  created_at: iso(now - 7 * 86_400_000),
  email: "ultra@example.com",
  sign_in: "active",
}

async function serve(page: Page) {
  const begun: unknown[] = []

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /accounts":
        return json({ data: [ultraAccount] })
      case "GET /providers":
        return json({
          data: [
            {
              name: "google-ai-ultra-subscription",
              kind: "google_ai_ultra_subscription",
              models: ultraModels,
              hidden_models: [],
              free: false,
              source: "",
              updated_at: iso(now),
            },
          ],
        })
      case "GET /gateway/models":
        return json({
          data: ultraModels.map((m) => ({
            name: `google-ai-ultra-subscription/${m}`,
            targets: [{ provider: "google-ai-ultra-subscription", upstream_model: m }],
            updated_at: iso(now),
            hidden: false,
            attributes: {
              context_window: { value: 1_048_576, source: "google_ai_ultra" },
              max_output: { value: 65_536, source: "google_ai_ultra" },
              input: { value: ["text", "image"], source: "google_ai_ultra" },
              reasoning: { value: true, source: "google_ai_ultra" },
              efforts: { value: ultraEfforts[m], source: "google_ai_ultra" },
            },
          })),
        })
      case "GET /gateway/egress":
        return json({
          providers: [{ provider: "google-ai-ultra-subscription", enabled: false }],
          nodes: [],
        })
      case "GET /accounts/acc_ultra/limits":
        // One window: the monthly allowance every plan model draws from (omp usage/google-ai-ultra.ts:127-130).
        return json({
          windows: [{ name: "month", used_percent: 57.5, resets_at: iso(now + 12 * 86_400_000) }],
          read_at: iso(now - 60_000),
        })
      case "POST /account-sign-ins":
        begun.push(request.postDataJSON())
        return json({
          id: "sgn_1",
          runtime: "google-ai-ultra",
          url: "https://accounts.google.example/o/oauth2/v2/auth?redirect_uri=http%3A%2F%2F127.0.0.1%3A51122%2Foauth2callback",
          paste: true,
          notice,
          notice_url: termsUrl,
          expires_in_seconds: 600,
        })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })

  return begun
}

async function ultraPage(page: Page, isMobile: boolean) {
  await page.goto("/settings/models")
  if (isMobile) await page.keyboard.press("Escape")
  const card = page
    .getByTestId("provider-card")
    .filter({ has: page.getByRole("link", { name: "Google AI Ultra", exact: true }) })
  await card.getByRole("link", { name: "Google AI Ultra", exact: true }).click()
  await expect(page.getByRole("heading", { name: "Google AI Ultra", level: 1 })).toBeVisible()

  return page.locator("main")
}

for (const theme of ["light", "dark"] as const) {
  test.describe(`${theme} mode`, () => {
    test.beforeEach(async ({ page }) => {
      await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    })

    test(`signing in shows Google's Unpaid Services terms before the link (${theme})`, async ({
      page,
      isMobile,
    }) => {
      const begun = await serve(page)
      const main = await ultraPage(page, isMobile)
      await main.getByRole("button", { name: "Add account" }).click()

      const dialog = page.getByRole("dialog")
      const note = dialog.getByTestId("sign-in-notice")
      await expect(note).toContainText(notice)
      await expect(note.getByRole("link", { name: "Read the terms" })).toHaveAttribute(
        "href",
        termsUrl,
      )
      await expect(
        dialog.getByPlaceholder("http://127.0.0.1:…/oauth2callback?code=…"),
      ).toBeVisible()
      expect(begun).toEqual([{ runtime: "google-ai-ultra" }])
      // The notice comes first, above the link to Google's page.
      const noteBox = await note.boundingBox()
      const linkBox = await dialog
        .getByRole("link", { name: "Open Google AI Ultra's sign-in page" })
        .boundingBox()
      expect(noteBox!.y).toBeLessThan(linkBox!.y)
      await shot(page, `google-ai-ultra-sign-in-notice-${theme}`)
    })

    test(`the account shows its monthly allowance (${theme})`, async ({ page, isMobile }) => {
      await serve(page)
      const main = await ultraPage(page, isMobile)

      const row = main.getByLabel("Google AI Ultra account ultra@example.com")
      const limits = row.getByTestId("limits")
      await expect(limits).toContainText("Month")
      await expect(
        limits.getByRole("meter", { name: "Month used by ultra@example.com" }),
      ).toHaveAttribute("aria-valuenow", "57.5")
      await expect(limits.getByTestId("limits-stale")).toHaveCount(0)
      await limits.scrollIntoViewIfNeeded()
      await shot(page, `google-ai-ultra-allowance-${theme}`)
    })
  })
}
