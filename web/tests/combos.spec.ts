import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Settings → Combos (issues #2052 and #2868), built, against a fake client API, on a phone and a desktop.

type Target = { provider: string; upstream_model: string }

const unknown = { source: "unknown" }
const model = (name: string, inTable: boolean, targets: Target[]) => ({
  name,
  in_table: inTable,
  targets,
  hidden: false,
  updated_at: "2026-12-19T00:00:00Z",
  attributes: {
    context_window: unknown,
    max_output: unknown,
    input: unknown,
    reasoning: unknown,
    efforts: unknown,
  },
})

const free = { provider: "opencode-free", upstream_model: "deepseek-v4.1-flash-free" }
const go = { provider: "opencode-go", upstream_model: "deepseek-v4.1-flash" }
const goEmber = { provider: "opencode-go", upstream_model: "muse-ember-1.1" }
const retired = { provider: "opencode-go", upstream_model: "muse-ember-1.0" }

const provider = (name: string, kind: string, models: string[]) => ({
  name,
  kind,
  models,
  hidden_models: [],
  free: kind === "opencode_free",
  source: "",
  updated_at: "2026-12-19T00:00:00Z",
})

async function fakeServer(page: Page) {
  const world = {
    models: [
      model("opencode-free/deepseek-v4.1-flash-free", false, [free]),
      model("opencode-go/deepseek-v4.1-flash", false, [go]),
      model("opencode-go/muse-ember-1.1", false, [goEmber]),
      model("muse-ember-1.1", true, [free, retired]),
    ],
  }
  const sent: string[] = []
  // The names another client made after the page read its list.
  const unlisted = new Set(["team-fast"])

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (call === "POST /gateway/models") {
      const { name, targets } = request.postDataJSON() as { name: string; targets: Target[] }
      sent.push(
        `${call} ${name} ${targets.map((t) => `${t.provider}/${t.upstream_model}`).join(",")}`,
      )
      if (unlisted.has(name)) {
        return json({ code: "conflict", message: `conflict: a model named "${name}" exists` }, 409)
      }
      const made = model(name, true, targets)
      world.models = [...world.models, made]
      return json(made, 201)
    }
    if (path.startsWith("/gateway/models/") && request.method() !== "GET") {
      const name = decodeURIComponent(path.slice("/gateway/models/".length))
      if (request.method() === "PUT") {
        const { targets } = request.postDataJSON() as { targets: Target[] }
        sent.push(`${call} ${targets.map((t) => `${t.provider}/${t.upstream_model}`).join(",")}`)
        const saved = model(name, true, targets)
        world.models = [...world.models.filter((m) => m.name !== name), saved]
        return json(saved)
      }
      sent.push(call)
      world.models = world.models.filter((m) => m.name !== name)
      return route.fulfill({ status: 204 })
    }

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /gateway/models":
        return json({ data: world.models })
      case "GET /providers":
        return json({
          data: [
            provider("opencode-free", "opencode_free", ["deepseek-v4.1-flash-free"]),
            provider("opencode-go", "opencode_go", ["deepseek-v4.1-flash", "muse-ember-1.1"]),
            provider("model-gateway", "model_gateway", []),
          ],
        })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })

  return { sent }
}

const fits = (page: Page) =>
  page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")

test.beforeEach(async ({ page }, info) => {
  await page.setViewportSize(
    info.project.name === "phone" ? { width: 390, height: 844 } : { width: 1440, height: 900 },
  )
})

// Scenario: the owner opens Combos from Settings, right after Models. muse-ember-1.1 is served from OpenCode Free and
// then a model OpenCode Go no longer lists, which is marked. The owner makes deepseek-v4.1-flash, free first and paid
// after, by picking each target and moving the free one up; then fixes muse-ember-1.1's stale target, then deletes it.
test("the owner makes, reorders and deletes a combo", async ({ page }, info) => {
  const { sent } = await fakeServer(page)
  // A toast under a phone's pointer stays hovered (worker note, PR #1298): a phone taps, as users do.
  const press = (name: string) => {
    const button = page.getByRole("button", { name, exact: true })
    return info.project.name === "phone" ? button.tap() : button.click()
  }
  await page.goto("/settings")
  await page.getByRole("link", { name: "Combos" }).first().click()
  await expect(page.getByRole("heading", { name: "Combos", level: 1 })).toBeVisible()

  const ember = page.locator('[data-combo="muse-ember-1.1"]')
  await expect(ember).toContainText("2 targets")
  await expect(ember.getByTestId("combo-stale")).toHaveText("1 not offered")
  await expect(ember.getByTestId("combo-target").nth(1)).toContainText("Not offered")
  expect(await fits(page)).toBe(true)
  await shot(page, "combos-list")

  await page.getByRole("button", { name: "New combo" }).click()
  await page.getByLabel("Name").fill("deepseek-v4.1-flash")
  await page.getByRole("button", { name: "Add target" }).click()
  await page.getByRole("option").filter({ hasText: "opencode-go/deepseek-v4.1-flash" }).click()
  await page.getByRole("button", { name: "Add target" }).click()
  await page
    .getByRole("option")
    .filter({ hasText: "opencode-free/deepseek-v4.1-flash-free" })
    .click()
  await page.getByRole("button", { name: "Move opencode-free/deepseek-v4.1-flash-free up" }).click()
  await expect(page.getByTestId("combo-target-row").first()).toContainText("opencode-free/")
  await shot(page, "combos-new")

  await press("Make combo")
  await expect(page.locator('[data-combo="deepseek-v4.1-flash"]')).toBeVisible()
  expect(sent).toEqual([
    "POST /gateway/models deepseek-v4.1-flash opencode-free/deepseek-v4.1-flash-free,opencode-go/deepseek-v4.1-flash",
  ])

  // Its name is taken now, so another "New combo" of it is refused rather than replacing it.
  await page.getByRole("button", { name: "New combo" }).click()
  await page.getByLabel("Name").fill("deepseek-v4.1-flash")
  await page.getByRole("button", { name: "Add target" }).click()
  await page.getByRole("option").filter({ hasText: "opencode-go/muse-ember-1.1" }).click()
  await press("Make combo")
  await expect(
    page.getByText("A combo named deepseek-v4.1-flash exists. Edit it instead."),
  ).toBeVisible()
  expect(sent).toHaveLength(1)
  await shot(page, "combos-duplicate")
  await page.getByRole("button", { name: "Cancel" }).click()
  await expect(page.getByRole("heading", { name: "New combo" })).toHaveCount(0)

  // A name another client took since the list was read: the server refuses it, and the sheet keeps what was typed.
  await page.getByRole("button", { name: "New combo" }).click()
  await page.getByLabel("Name").fill("team-fast")
  await page.getByRole("button", { name: "Add target" }).click()
  await page.getByRole("option").filter({ hasText: "opencode-go/muse-ember-1.1" }).click()
  await press("Make combo")
  await expect(page.getByRole("dialog", { name: "New combo" })).toContainText(
    'a model named "team-fast" exists',
  )
  await expect(page.getByLabel("Name")).toHaveValue("team-fast")
  await expect(page.getByTestId("combo-target-row")).toHaveCount(1)
  expect(await fits(page)).toBe(true)
  await shot(page, "combos-taken-409")
  await page.getByRole("button", { name: "Cancel" }).click()
  await expect(page.getByRole("heading", { name: "New combo" })).toHaveCount(0)

  await page.getByRole("button", { name: "Edit muse-ember-1.1" }).click()
  await expect(page.getByRole("dialog").getByTestId("stale-target")).toHaveCount(1)
  await shot(page, "combos-edit-stale")
  await page.getByRole("button", { name: "Remove opencode-go/muse-ember-1.0" }).click()
  await page.getByRole("button", { name: "Add target" }).click()
  await page.getByRole("option").filter({ hasText: "opencode-go/muse-ember-1.1" }).click()
  await press("Save")
  await expect(ember.getByTestId("combo-stale")).toHaveCount(0)

  await page.getByRole("button", { name: "Delete muse-ember-1.1" }).click()
  await page.getByRole("button", { name: "Delete", exact: true }).click()
  await expect(ember).toHaveCount(0)
  expect(sent.slice(2)).toEqual([
    "PUT /gateway/models/muse-ember-1.1 opencode-free/deepseek-v4.1-flash-free,opencode-go/muse-ember-1.1",
    "DELETE /gateway/models/muse-ember-1.1",
  ])
})
