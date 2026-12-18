import { devices, expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// Mobile chat composer layout and running-turn visibility with the software keyboard open (issue #2264).

const chat = {
  id: "cht_1",
  title: "composer mobile",
  bot: "bot_builder",
  provider: "claude-subscription",
  model: "claude-opus-5-5",
  effort: "",
  working: true,
  coordinator: true,
  context_usage: {
    context_window: 200000,
    reserve_tokens: 16384,
    tokens: 42000,
    percent: 21,
  },
  created_at: "2026-12-07T09:00:00Z",
  updated_at: "2026-12-07T09:00:00Z",
}

const builder = {
  id: "bot_builder",
  main: true,
  name: "builder",
  provider: "claude-subscription",
  model: "claude-opus-5-5",
  effort: "",
  instructions: "",
  memory: "",
  memory_limit: 2200,
  skills: [],
  skills_off: [],
  tools: [],
  tools_off: [],
  connections: { limited: false, names: [] },
  workers: { limited: false, names: [] },
  scopes: {},
  tool_display: "on",
  guaranteed_dispatches: 4,
  created_at: "2026-12-07T09:00:00Z",
  updated_at: "2026-12-07T09:00:00Z",
}

const models = [
  { provider: "claude-subscription", name: "claude-opus-5-5", kind: "claude_subscription" },
  {
    provider: "claude-subscription",
    name: "claude-sonnet-4-5",
    display_name: "Claude Sonnet 4.5",
    kind: "claude_subscription",
  },
  { provider: "gateway", name: "plain-mini", kind: "model_gateway" },
]

const gatewayModels = [
  {
    name: "claude-subscription/claude-opus-5-5",
    targets: [{ provider: "anthropic", upstream_model: "claude-opus-5-5" }],
    updated_at: "2026-12-07T09:00:00Z",
    attributes: {
      context_window: { source: "unknown" },
      max_output: { source: "unknown" },
      input: { source: "unknown" },
      reasoning: { value: true, source: "models_dev" },
      efforts: { value: ["low", "medium", "high", "max"], source: "models_dev" },
    },
  },
  {
    name: "claude-subscription/claude-sonnet-4-5",
    display_name: "Claude Sonnet 4.5",
    targets: [{ provider: "anthropic", upstream_model: "claude-sonnet-4-5" }],
    updated_at: "2026-12-07T09:00:00Z",
    attributes: {
      context_window: { source: "unknown" },
      max_output: { source: "unknown" },
      input: { source: "unknown" },
      reasoning: { value: true, source: "models_dev" },
      efforts: { value: ["low", "medium", "high", "max"], source: "models_dev" },
    },
  },
  {
    name: "plain-mini",
    targets: [{ provider: "openai", upstream_model: "plain-mini" }],
    updated_at: "2026-12-07T09:00:00Z",
    attributes: {
      context_window: { source: "unknown" },
      max_output: { source: "unknown" },
      input: { source: "unknown" },
      reasoning: { value: false, source: "models_dev" },
      efforts: { value: [], source: "models_dev" },
    },
  },
]

const messages = Array.from({ length: 12 }, (_, i) => ({
  seq: i + 1,
  chat_id: chat.id,
  role: i % 2 === 0 ? "owner" : "coordinator",
  text:
    i % 2 === 0
      ? `Check step ${i + 1} on the mobile chat layout.`
      : `Investigating step ${i + 1} and verifying how the composer behaves on a narrow screen.`,
  created_at: "2026-12-07T09:00:00Z",
}))

type Stream = { push: (text: string) => void; end: () => void }
type PageGlobal = typeof globalThis & { streams?: Stream[] }

const sseState = (working: boolean) => `event: state\ndata: ${JSON.stringify({ working })}\n\n`

const unmocked: string[] = []

async function setupServer(page: Page, initialChat = chat) {
  let currentChat = { ...initialChat }
  await page.addInitScript(() => {
    const g = globalThis as unknown as PageGlobal
    const streams: Stream[] = []
    g.streams = streams
    const real = g.fetch.bind(globalThis)
    g.fetch = (input, init) => {
      const url = input instanceof Request ? input.url : String(input)
      if (!/\/chats\/[^/]+\/stream/.test(url)) return real(input, init)
      const encoder = new TextEncoder()
      let writer: ReadableStreamDefaultController<Uint8Array> | undefined
      const body = new ReadableStream<Uint8Array>({ start: (c) => void (writer = c) })
      streams.push({
        push: (text) => writer?.enqueue(encoder.encode(text)),
        end: () => writer?.close(),
      })
      return Promise.resolve(
        new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } }),
      )
    }
  })

  unmocked.length = 0
  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (path === "/me") return json({ id: "usr_1", name: "admin", kind: "owner" })
    if (path === "/me/preferences") return json({})
    if (path === "/events/stream") {
      return route.fulfill({ status: 200, contentType: "text/event-stream", body: "" })
    }
    if (path === "/bots") return json({ data: [builder] })
    if (path === "/models") return json({ data: models })
    if (path === "/gateway/models") return json({ data: gatewayModels })
    if (path === "/skills") return json({ data: [] })
    if (path === "/routines") return json({ data: [] })
    if (path === "/chats") return json({ data: [currentChat] })
    if (path === `/chats/${chat.id}`) {
      if (route.request().method() === "PATCH") {
        const patch = route.request().postDataJSON() as Partial<typeof currentChat>
        currentChat = { ...currentChat, ...patch }
      }
      return json(currentChat)
    }
    if (path === `/chats/${chat.id}/messages`) {
      return json({ data: messages, next_after: messages.length, has_more: false })
    }
    if (path === `/chats/${chat.id}/queue`) return json({ data: [] })
    if (path === `/chats/${chat.id}/runs`) return json({ data: [] })
    if (path === `/chats/${chat.id}/questions`) return json({ data: [] })
    if (path === `/chats/${chat.id}/approvals`) return json({ data: [] })
    if (path === `/chats/${chat.id}/connection-requests`) return json({ data: [] })
    if (path === `/chats/${chat.id}/setup-changes`) return json({ data: [] })
    if (path === "/approvals") return json({ data: [] })
    if (path === "/connection-requests") return json({ data: [] })
    if (path === "/questions") return json({ data: [] })
    if (path === "/runs") return json({ data: [] })
    if (path === "/tasks") return json({ data: [], runs: [], after: 0 })
    if (path === "/inbox") return json({ data: [], unread_count: 0 })
    if (path === "/notifications/status") return json({ configured: false })

    unmocked.push(path)
    return json({ code: "not_found", message: "not found" }, 404)
  })
}

async function openWorkingChat(page: Page) {
  await page.goto(`/chats/${chat.id}`)
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible()
  await page.waitForFunction(() => Boolean((globalThis as unknown as PageGlobal).streams?.length))
  await page.evaluate((frame) => {
    const g = globalThis as unknown as PageGlobal
    g.streams?.at(-1)?.push(frame)
  }, sseState(true))
  await expect(page.getByRole("button", { name: "Stop" })).toBeVisible()
  await expect(page.getByText("Working", { exact: true })).toBeVisible()
  await expect(page.getByRole("combobox", { name: /Model:/ })).toBeVisible()
  await expect(page.getByRole("button", { name: /Effort:/ })).toHaveCount(0)
  expect(unmocked).not.toContain("/setup-changes")
}

async function assertFooterControlsDoNotOverlap(page: Page) {
  const form = page.locator("form").filter({ has: page.getByRole("textbox", { name: "Message" }) })
  const formBox = await form.boundingBox()
  expect(formBox).not.toBeNull()

  const controls = [
    page.getByRole("button", { name: "Add" }),
    page.getByRole("button", { name: /Context:/ }),
    page.getByRole("combobox", { name: /Model:/ }),
    page.getByRole("button", { name: "Stop" }),
  ]

  const boxes = []
  for (const control of controls) {
    await expect(control).toBeVisible()
    const box = await control.boundingBox()
    expect(box).not.toBeNull()
    boxes.push(box!)
  }

  for (const box of boxes) {
    expect(box.x).toBeGreaterThanOrEqual(formBox!.x - 1)
    expect(box.x + box.width).toBeLessThanOrEqual(formBox!.x + formBox!.width + 1)
  }

  for (let i = 0; i < boxes.length - 1; i++) {
    const left = boxes[i]!
    const right = boxes[i + 1]!
    expect(
      left.x + left.width,
      `footer control ${i} right (${left.x + left.width}) overlaps control ${i + 1} left (${right.x})`,
    ).toBeLessThanOrEqual(right.x + 0.5)
  }
}

async function assertWorkingStatusVisibleAboveComposer(page: Page) {
  const working = page.getByText("Working", { exact: true })
  const form = page.locator("form").filter({ has: page.getByRole("textbox", { name: "Message" }) })
  const scroll = page.locator('[role="log"]')

  const workingBox = await working.boundingBox()
  const formBox = await form.boundingBox()
  const scrollBox = await scroll.boundingBox()

  expect(workingBox).not.toBeNull()
  expect(formBox).not.toBeNull()
  expect(scrollBox).not.toBeNull()

  expect(workingBox!.y).toBeGreaterThanOrEqual(scrollBox!.y)
  expect(workingBox!.y + workingBox!.height).toBeLessThanOrEqual(
    scrollBox!.y + scrollBox!.height + 1,
  )
  expect(workingBox!.y + workingBox!.height).toBeLessThanOrEqual(formBox!.y + 1)

  // What the reader sees ends at the visual viewport, which the software keyboard shrinks (issue #2273).
  const visibleHeight = await page.evaluate(
    () => (globalThis as unknown as ViewportGlobal).visualViewport?.height ?? 0,
  )
  expect(formBox!.y + formBox!.height).toBeLessThanOrEqual(visibleHeight + 1)
}

// The conversation scrolls to its end a frame after its box shrinks (use-stick-to-bottom scrolls on the next
// animation frame), so the boxes are read once the scroller holding "Working" is at its end, not after a fixed
// delay (issue #2642).
async function waitForConversationAtEnd(page: Page) {
  const working = page.getByText("Working", { exact: true })
  await expect
    .poll(() =>
      working.evaluate((el) => {
        let node = el.parentElement
        while (node && node.scrollHeight <= node.clientHeight) node = node.parentElement
        return node ? node.scrollHeight - node.scrollTop - node.clientHeight : 0
      }),
    )
    .toBeLessThanOrEqual(1)
}

const { defaultBrowserType: _iphoneBrowser, ...iPhone14Profile } = devices["iPhone 14"]

function composerDockLocator(page: Page) {
  return page
    .locator("form")
    .filter({ has: page.getByRole("textbox", { name: "Message" }) })
    .locator("..")
}

async function dockPaddingBottom(page: Page) {
  const dock = composerDockLocator(page)
  await expect(dock).toBeVisible()
  return dock.evaluate((el) => {
    const view = el.ownerDocument.defaultView
    return view ? Number.parseFloat(view.getComputedStyle(el).paddingBottom) : 0
  })
}

type ViewportGlobal = typeof globalThis & {
  innerHeight: number
  visualViewport?: EventTarget & { height: number }
}

async function openSimulatedKeyboard(page: Page, width: number, visibleHeight: number) {
  // Keep window.innerHeight at the pre-keyboard iPhone viewport height while shrinking the
  // viewport to the visible area above the software keyboard so both layout/scroll resize and
  // visualViewport keyboard detection (innerHeight - visualViewport.height > 150px) fire together.
  const fullHeight = await page.evaluate(
    () => (globalThis as unknown as ViewportGlobal).innerHeight,
  )
  await page.evaluate((h) => {
    Object.defineProperty(globalThis, "innerHeight", { configurable: true, get: () => h })
  }, fullHeight)
  await page.setViewportSize({ width, height: visibleHeight })
  await page.evaluate(() => {
    const vv = (globalThis as unknown as ViewportGlobal).visualViewport
    vv?.dispatchEvent(new Event("resize"))
  })
}

test.describe("iPhone 14 mobile composer", () => {
  test.use(iPhone14Profile)

  test("composer fits 390px, 375px and 360px phone viewports with keyboard open and keeps working status visible", async ({
    page,
  }, testInfo) => {
    test.skip(testInfo.project.name !== "phone", "phone viewport scenario")
    await setupServer(page)

    // iPhone 14 portrait profile (390x664 Safari viewport, scale 3, touch, iOS UA).
    await openWorkingChat(page)

    const composerDock = composerDockLocator(page)
    await expect(composerDock).not.toHaveAttribute("data-keyboard-open", "true")
    expect(await dockPaddingBottom(page)).toBeGreaterThanOrEqual(15)

    // Focus the composer and simulate the software keyboard opening (~300px tall -> 390x364 visible).
    await page.getByRole("textbox", { name: "Message" }).click()
    await openSimulatedKeyboard(page, 390, 364)

    await expect(composerDock).toHaveAttribute("data-keyboard-open", "true")
    await waitForConversationAtEnd(page)
    await shot(page, "composer-390-keyboard")
    await assertFooterControlsDoNotOverlap(page)
    await assertWorkingStatusVisibleAboveComposer(page)
    expect(await dockPaddingBottom(page)).toBeLessThanOrEqual(8)

    // Narrower phone portrait width (360px) in the same keyboard-open state.
    await page.setViewportSize({ width: 360, height: 364 })
    await page.evaluate(() => {
      const vv = (globalThis as unknown as ViewportGlobal).visualViewport
      vv?.dispatchEvent(new Event("resize"))
    })

    await expect(composerDock).toHaveAttribute("data-keyboard-open", "true")
    await waitForConversationAtEnd(page)
    expect(await dockPaddingBottom(page)).toBeLessThanOrEqual(8)
    await shot(page, "composer-360-keyboard")
    await assertFooterControlsDoNotOverlap(page)
    await assertWorkingStatusVisibleAboveComposer(page)

    // iOS Safari's visualViewport-only shrink at 375px (layout height stays 664px while visualViewport.height
    // shrinks to 364px): the app frame follows the visible area, so Stop and Working stay above the keyboard.
    await page.setViewportSize({ width: 375, height: 664 })
    await page.evaluate(() => {
      const vv = (globalThis as unknown as ViewportGlobal).visualViewport
      vv?.dispatchEvent(new Event("resize"))
    })
    await expect(composerDock).not.toHaveAttribute("data-keyboard-open", "true")
    await waitForConversationAtEnd(page)
    expect(await dockPaddingBottom(page)).toBeGreaterThanOrEqual(15)
    await shot(page, "composer-375-keyboard-closed")
    await assertWorkingStatusVisibleAboveComposer(page)

    await page.evaluate(() => {
      const vv = (globalThis as unknown as ViewportGlobal).visualViewport
      if (!vv) return
      Object.defineProperty(vv, "height", { configurable: true, get: () => 364 })
      vv.dispatchEvent(new Event("resize"))
    })
    await expect(composerDock).toHaveAttribute("data-keyboard-open", "true")
    await waitForConversationAtEnd(page)
    expect(await dockPaddingBottom(page)).toBeLessThanOrEqual(8)
    // SidebarProvider's wrapper must also follow visualViewport.height, not stay at min-h-dvh (issue #2670).
    const wrapperBox = await page.locator('[data-slot="sidebar-wrapper"]').boundingBox()
    expect(wrapperBox).not.toBeNull()
    expect(wrapperBox!.y + wrapperBox!.height).toBeLessThanOrEqual(365)
    await shot(page, "composer-375-keyboard-open")
    await assertFooterControlsDoNotOverlap(page)
    await assertWorkingStatusVisibleAboveComposer(page)
  })
})

test("desktop composer keeps full model and effort labels without overlap", async ({
  page,
}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop viewport scenario")
  await setupServer(page)

  await openWorkingChat(page)
  await expect(page.getByRole("combobox", { name: /Model:.*Effort: Default/ })).toBeVisible()
  await shot(page, "composer-desktop")
  await assertFooterControlsDoNotOverlap(page)
  await assertWorkingStatusVisibleAboveComposer(page)
})

// Issue #2612: four-control footer ([+] · context meter · [model · effort ▾] · Send) with no truncation at 375 px,
// "+" menu for attach and Vault secret, merged model+effort popup with keyboard support, and no effort for
// non-reasoning models.
test("composer footer + menu and merged model-effort picker work on desktop and 375px phone", async ({
  page,
}, testInfo) => {
  const isPhone = testInfo.project.name === "phone"
  if (isPhone) {
    await page.setViewportSize({ width: 375, height: 667 })
  }
  await setupServer(page, {
    ...chat,
    model: "claude-sonnet-4-5",
    effort: "high",
    working: false,
  })
  await page.goto(`/chats/${chat.id}`)
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible()

  const addButton = page.getByRole("button", { name: "Add" })
  const contextButton = page.getByRole("button", { name: /Context:/ })
  const modelTrigger = page.getByRole("combobox", {
    name: "Model: Claude Sonnet 4.5, Effort: High",
  })
  const sendButton = page.getByRole("button", { name: "Send" })

  await expect(addButton).toBeVisible()
  await expect(contextButton).toBeVisible()
  await expect(modelTrigger).toBeVisible()
  await expect(sendButton).toBeVisible()
  await expect(page.getByRole("button", { name: /^Effort:/ })).toHaveCount(0)

  // Verify the model name and effort word are not truncated, even at 375 px.
  await expect(modelTrigger).toContainText("Claude Sonnet 4.5")
  await expect(modelTrigger).toContainText("High")
  const truncated = await modelTrigger.evaluate((el) => {
    const spans = Array.from(
      (
        el as unknown as {
          querySelectorAll(selector: string): Iterable<{
            scrollWidth: number
            clientWidth: number
          }>
        }
      ).querySelectorAll("span"),
    )
    return spans.some((span) => span.scrollWidth > span.clientWidth + 1)
  })
  expect(truncated).toBe(false)

  // 1. "+" menu shows "Add photos or files" and "Add secret to Vault", and opens InlineSecretSheet.
  await addButton.click()
  await expect(page.getByRole("menuitem", { name: "Add photos or files" })).toBeVisible()
  await expect(page.getByRole("menuitem", { name: "Add secret to Vault" })).toBeVisible()
  await shot(page, "composer-plus-menu")

  await page.getByRole("menuitem", { name: "Add secret to Vault" }).click()
  await expect(page.getByRole("heading", { name: "Add secret to Vault" })).toBeVisible()
  await page.getByRole("button", { name: "Cancel" }).click()
  await expect(page.getByRole("heading", { name: "Add secret to Vault" })).toHaveCount(0)

  // 2. Open model+effort popup by keyboard, pick an effort by keyboard, and close with Escape.
  await modelTrigger.focus()
  await page.keyboard.press("Enter")
  const effortGroup = page.getByRole("radiogroup", { name: "Effort" })
  await expect(effortGroup).toBeVisible()
  await shot(page, "composer-model-effort-popup")

  await expect(page.getByRole("combobox", { name: "Search models" })).toBeFocused()
  await page.keyboard.press("Tab")
  await expect(effortGroup.getByRole("radio", { name: "High" })).toBeFocused()
  await page.keyboard.press("ArrowDown")
  await expect(effortGroup.getByRole("radio", { name: "Max" })).toBeChecked()
  await page.keyboard.press("Escape")
  await expect(effortGroup).toHaveCount(0)
  await expect(
    page.getByRole("combobox", { name: "Model: Claude Sonnet 4.5, Effort: Max" }),
  ).toBeVisible()

  // 3. Model without reasoning shows no effort word and no effort column.
  await page.getByRole("combobox", { name: "Model: Claude Sonnet 4.5, Effort: Max" }).click()
  await page.getByRole("option", { name: /plain-mini/ }).click()
  const plainTrigger = page.getByRole("combobox", { name: "Model: plain-mini" })
  await expect(plainTrigger).toBeVisible()
  await expect(page.getByRole("radiogroup", { name: "Effort" })).toHaveCount(0)
  await shot(page, "composer-no-reasoning")
})

// Issue #2631: the owner removed Prompt Stash, so a typed draft leaves the footer as [+] · context · model · Send.
test("a typed draft shows no Stash control in the composer footer", async ({ page }, testInfo) => {
  if (testInfo.project.name === "phone") await page.setViewportSize({ width: 375, height: 667 })
  await setupServer(page, { ...chat, working: false })
  await page.goto(`/chats/${chat.id}`)

  const box = page.getByRole("textbox", { name: "Message" })
  await box.fill("Check the migration diff carefully before the merge.")
  await expect(page.getByRole("button", { name: "Send" })).toBeEnabled()
  await expect(page.getByRole("button", { name: /stash/i })).toHaveCount(0)
  await shot(page, "composer-draft")
})
