import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// A plugin's page opened from the menu (issue #3081), on the real client API and against the example plugin's own
// server (tests/plugins): the menu's entry, the page and its button, a reload, the owner's card and a failed opening.
// tests/plugins holds a call for 8 seconds, so that a card can outlive the call that asked.

const phone = { width: 412, height: 839 }

test.beforeEach(async ({ page }) => {
  const theme = process.env.UI_THEME ?? "light"
  await page.addInitScript((t) => localStorage.setItem("theme", t), theme)
  const login = await page.request.post("/api/v1/session", {
    data: { username: "owner", password: "browser tests" },
  })
  expect(login.status()).toBe(204)
})

test.afterEach(async ({ page }) => {
  const { data } = await (await page.request.get("/api/v1/approvals?status=pending")).json()
  for (const { id } of data as { id: string }[]) {
    await page.request.post(`/api/v1/approvals/${id}/decision`, { data: { decision: "reject" } })
  }
  await setPolicy(page, "open_hello", "allow")
  await setPolicy(page, "say_hello", "allow")
})

async function setPolicy(page: Page, tool: string, policy: string) {
  const set = await page.request.put(`/api/v1/integrations/mcp/connections/hello/actions/${tool}`, {
    data: { policy },
  })
  expect(set.ok(), await set.text()).toBe(true)
}

// opens counts what would call the plugin's tool to open it.
function opens(page: Page) {
  const seen: string[] = []
  page.on("request", (r) => {
    if (r.method() === "POST" && r.url().endsWith("/api/v1/mcp-app-views")) seen.push(r.url())
  })

  return seen
}

const isPhone = (page: Page) => (page.viewportSize()?.width ?? 0) < 768

async function press(page: Page, server: string) {
  if (isPhone(page)) await page.getByRole("button", { name: "Menu" }).click()
  await page
    .getByRole("navigation", { name: "Apps from MCP servers" })
    .getByRole("link", { name: `Hello ${server}` })
    .click()
}

const helloPage = (page: Page) => page.frameLocator('iframe[title="Hello"]')

for (const [device, size] of [
  ["desktop", undefined],
  ["phone", phone],
] as const) {
  test.describe(device, () => {
    if (size) test.use({ viewport: size, hasTouch: true, isMobile: true })

    // Scenario: the owner opens the page from the menu, which names its server; the page fills the screen and its
    // button works. A reload shows what was kept and calls nothing, and so does a link to the page.
    test("the menu opens the plugin's page and a reload does not", async ({ page }) => {
      const opened = opens(page)
      await page.goto("/inbox")

      if (isPhone(page)) await page.getByRole("button", { name: "Menu" }).click()
      const entry = page.getByRole("link", { name: "Hello hello" })
      await expect(entry).toBeVisible()
      await shot(page, "menu")
      expect(opened).toHaveLength(0)
      await entry.click()

      const frame = helloPage(page)
      await expect(frame.locator("#greeting")).toHaveText("Hello from the plugin's server.")
      await expect(page.getByText("from mcp:hello")).toBeVisible()
      expect(opened).toHaveLength(1)

      const iframe = page.locator('iframe[title="Hello"]')
      await expect(iframe).toHaveAttribute("sandbox", "allow-scripts allow-forms")
      const box = await iframe.boundingBox()
      const viewport = page.viewportSize()
      expect((box?.y ?? 0) + (box?.height ?? 0)).toBeGreaterThan((viewport?.height ?? 0) - 4)
      await shot(page, "page")

      await frame.getByLabel("Your name").fill("Ada")
      await frame.getByRole("button", { name: "Say hello" }).click()
      await expect(frame.locator("#greeting")).toHaveText("Hello, Ada!")
      await shot(page, "page-after-button")

      await page.reload()
      await expect(frame.locator("#greeting")).toHaveText("Hello from the plugin's server.")
      expect(opened).toHaveLength(1)
    })

    // Scenario: the button's tool asks. The card is above the page, which waits; approved, the call runs. The Inbox
    // shows the same card, as the owner's own.
    test("a held call waits for the card beside the page", async ({ page }) => {
      await setPolicy(page, "say_hello", "ask")
      await page.goto("/inbox")
      await press(page, "hello")

      const frame = helloPage(page)
      await expect(frame.locator("#greeting")).toHaveText("Hello from the plugin's server.")
      await frame.getByLabel("Your name").fill("Ada")
      await frame.getByRole("button", { name: "Say hello" }).click()

      const card = page.getByRole("region", { name: /^Approval needed: / })
      await expect(card).toContainText('{"name":"Ada"}')
      await expect(card).toContainText("asked by owner")
      await expect(frame.locator("#greeting")).toHaveText("Hello from the plugin's server.")
      await shot(page, "approval-card")

      await card.getByRole("button", { name: "Approve" }).click()
      await expect(frame.locator("#greeting")).toHaveText("Hello, Ada!")
      await expect(card).toHaveCount(0)

      // The next press's card, as the Inbox shows it.
      await frame.getByRole("button", { name: "Say hello" }).click()
      await expect(card).toBeVisible()
      await page.goto("/inbox")
      const row = page.getByText(/^say_hello: hello/).first()
      await expect(page.getByText("Your request").first()).toBeAttached()
      await shot(page, "inbox-list")
      await row.click()
      await expect(card).toBeVisible()
      await shot(page, "approval-in-inbox")
    })

    // Scenario: nobody answers in time. The page says the call waits; the card stays through a reload, in the Inbox
    // too. Approved there, nothing runs by itself; the same press runs it once, and the next one asks again.
    test("a card answered late lets the same press run once", async ({ page }) => {
      test.skip(isPhone(page), "nothing in it differs on a phone, and it waits a hold out")
      await setPolicy(page, "say_hello", "ask")
      await page.goto("/inbox")
      await press(page, "hello")

      const frame = helloPage(page)
      const say = async () => {
        await frame.getByLabel("Your name").fill("Lin")
        await frame.getByRole("button", { name: "Say hello" }).click()
      }
      await say()
      await expect(frame.locator("#greeting")).toContainText("waits for your approval", {
        timeout: 15_000,
      })

      const card = page.getByRole("region", { name: /^Approval needed: / })
      await page.reload()
      await expect(card).toBeVisible()

      await page.goto("/inbox")
      await page
        .getByText(/^say_hello: hello/)
        .first()
        .click()
      await expect(card).toBeVisible()
      await card.getByRole("button", { name: "Approve" }).click()
      await expect(card).toHaveCount(0)

      await page.goto("/apps/hello/open_hello")
      await expect(frame.locator("#greeting")).toHaveText("Hello from the plugin's server.")
      await say()
      await expect(frame.locator("#greeting")).toHaveText("Hello, Lin!")

      await say()
      await expect(card).toBeVisible()
      await card.getByRole("button", { name: "Decline" }).click()
      await expect(frame.locator("#greeting")).toHaveText("You declined say_hello. It has not run.")
    })

    // Scenario: a plugin whose server is off says so and offers to try again; its address alone opens nothing, and an
    // entry that is not there says so.
    test("an opening that fails says why", async ({ page }) => {
      const opened = opens(page)
      await page.goto("/apps/offline/open_hello")
      await expect(page.getByText("Hello is not open")).toBeVisible()
      expect(opened).toHaveLength(0)

      await page.getByRole("button", { name: "Open", exact: true }).click()
      await expect(page.getByText("Hello did not open")).toBeVisible()
      await expect(page.getByRole("button", { name: "Try again" })).toBeVisible()
      await shot(page, "failed-open")

      await page.goto("/apps/hello/gone")
      await page.getByRole("button", { name: "Open", exact: true }).click()
      await expect(page.getByRole("alert")).toContainText("no such page is offered")
    })
  })
}
