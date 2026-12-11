import { expect, test, type Page } from "@playwright/test"

import { fullToolAccess, toolFamilies } from "./fixtures/tools.js"
import { shot } from "./shot.js"

// A Bot's question to another Bot (issue #2250, part 3), against a fake client API: the asking chat shows a row for
// each ask (waiting, answered, failed) that opens the chat the asked Bot answers in; that chat shows the question
// with a link back. On a phone and a desktop.

const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString()

const bot = (id: string, position: number) => ({
  id,
  main: id === "coordinator",
  name: id === "analyst" ? "Analyst" : id === "finance" ? "Finance" : id,
  position,
  main_chat: `cht_${id}`,
  instructions: "",
  memory: "",
  memory_limit: 2200,
  skills: [],
  skills_off: [],
  fallbacks: [],
  preset: "full",
  tool_access: fullToolAccess,
  tool_display: "on",
  guaranteed_dispatches: 4,
  tools: [],
  tools_off: [],
  connections: { limited: false, names: [] },
  workers: { limited: false, names: [] },
  bots: { limited: id !== "analyst", names: [] },
  scopes: {},
  created_at: ago(86400),
  updated_at: ago(86400),
})

const chat = (id: string, botId: string, title: string, more: object = {}) => ({
  id,
  title,
  bot: botId,
  working: false,
  coordinator: true,
  created_at: ago(3600),
  updated_at: ago(600),
  ...more,
})

type Ask = { id: string; state: "pending" | "answered" | "failed"; question: string }

const askCard = (a: Ask, work: string) => ({
  id: a.id,
  from_bot: "analyst",
  from_chat: "cht_analyst",
  to_bot: "finance",
  work_chat: work,
  state: a.state,
  question: a.question,
  ...(a.state === "pending" ? {} : { settled_at: ago(30) }),
})

const asks: Ask[] = [
  { id: "ask_1", state: "answered", question: "What was the revenue in November?" },
  { id: "ask_2", state: "failed", question: "Who approved the refund?" },
  { id: "ask_3", state: "pending", question: "How many invoices are overdue?" },
]

const analystLines = [
  {
    seq: 1,
    chat_id: "cht_analyst",
    role: "owner",
    text: "Prepare the monthly summary",
    created_at: ago(900),
  },
  {
    seq: 2,
    chat_id: "cht_analyst",
    role: "system",
    kind: "wake",
    text: "Asked Finance: What was the revenue in November?",
    display_text: "Asked Finance: What was the revenue in November?",
    bot_ask: askCard(asks[0]!, "cht_work_1"),
    created_at: ago(800),
  },
  {
    seq: 3,
    chat_id: "cht_analyst",
    role: "system",
    kind: "wake",
    text: "<bot_answer>",
    display_text: "Finance answered: 1.2 billion VND",
    created_at: ago(700),
  },
  {
    seq: 4,
    chat_id: "cht_analyst",
    role: "system",
    kind: "wake",
    text: "Asked Finance: Who approved the refund?",
    display_text: "Asked Finance: Who approved the refund?",
    bot_ask: askCard(asks[1]!, "cht_work_2"),
    created_at: ago(600),
  },
  {
    seq: 5,
    chat_id: "cht_analyst",
    role: "system",
    kind: "wake",
    text: "<bot_answer>",
    display_text: "Finance could not answer: no answer",
    created_at: ago(500),
  },
  {
    seq: 6,
    chat_id: "cht_analyst",
    role: "system",
    kind: "wake",
    text: "Asked Finance: How many invoices are overdue?",
    display_text: "Asked Finance: How many invoices are overdue?",
    bot_ask: askCard(asks[2]!, "cht_work_3"),
    created_at: ago(60),
  },
]

const workLines = [
  {
    seq: 1,
    chat_id: "cht_work_3",
    role: "system",
    kind: "wake",
    text: "<bot_question>",
    display_text: "Analyst asks: How many invoices are overdue?",
    bot_ask: askCard(asks[2]!, "cht_work_3"),
    created_at: ago(60),
  },
]

// The notice the asked Bot's own main chat keeps of an ask (issue #2454).
const financeLines = [
  {
    seq: 11,
    chat_id: "cht_finance",
    role: "system",
    kind: "wake",
    text: "Analyst asked Finance: What was the revenue in November?",
    display_text: "Analyst asked Finance: What was the revenue in November?",
    bot_ask: {
      ...askCard(asks[0]!, "cht_work_1"),
      answer: "1.2 billion VND",
    },
    created_at: ago(800),
  },
]

async function fakeServer(
  page: Page,
  extra: {
    lines?: Record<string, object[]>
    chats?: { id: string; bot: string }[]
    botsDelay?: number
    names?: Record<string, string>
  } = {},
) {
  const bots = [bot("coordinator", 0), bot("analyst", 1), bot("finance", 2)].map((b) => ({
    ...b,
    name: extra.names?.[b.id] ?? b.name,
  }))
  const chats = [
    chat("cht_coordinator", "coordinator", "Plans"),
    chat("cht_analyst", "analyst", "Monthly summary"),
    chat("cht_finance", "finance", "Ledger"),
    chat("cht_work_3", "finance", "Asked by Analyst: How many invoices are overdue?", {
      work: true,
    }),
    ...(extra.chats ?? []),
  ]
  const linesOf: Record<string, object[]> = {
    cht_analyst: analystLines,
    cht_work_3: workLines,
    cht_finance: financeLines,
    ...extra.lines,
  }

  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    const open = chats.find((c) => path.startsWith(`/chats/${c.id}`))
    if (open && path.endsWith("/stream")) {
      return route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: (linesOf[open.id] ?? [])
          .map(
            (m) =>
              `id: ${(m as { seq: number }).seq}\nevent: message\ndata: ${JSON.stringify(m)}\n\n`,
          )
          .join(""),
      })
    }
    if (open && path.endsWith("/messages"))
      return json({ data: [], next_after: 0, has_more: false })
    if (open && path === `/chats/${open.id}`) return json(open)

    const lookOf = /^\/bots\/([^/]+)\/look-around$/.exec(path)
    if (lookOf) {
      return json({
        bot_id: lookOf[1],
        on: false,
        every: "4h",
        focus: "",
        zone: "",
        zone_used: "UTC",
        stored: false,
        looks: [],
      })
    }
    const one = /^\/bots\/([^/]+)$/.exec(path)
    if (one) {
      const found = bots.find((b) => b.id === one[1])

      return found ? json(found) : json({ code: "not_found", message: "not found" }, 404)
    }

    switch (path) {
      case "/me":
        return json({ id: "usr_1", name: "admin", kind: "owner" })
      case "/push/subscriptions":
        return json({ public_key: "BKey", data: [] })
      case "/chats": {
        const of = new URL(route.request().url()).searchParams.get("bot")

        return json({ data: of ? chats.filter((c) => c.bot === of) : chats })
      }
      case "/bots":
        if (extra.botsDelay) await new Promise((r) => setTimeout(r, extra.botsDelay))

        return json({ data: bots })
      case "/tools":
        return json({ data: toolFamilies })
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      case "/questions":
      case "/approvals":
      case "/routines":
      case "/channels/lark":
      case "/departments":
      case "/hosts":
      case "/integrations":
      case "/models":
      case "/nodes":
      case "/profiles":
      case "/skills":
        return json({ data: [] })
      default:
        return json({ code: "not_found", message: "not found" }, 404)
    }
  })
}

// Scenario: the asking chat has a row for each ask with how it stands, and the answer or the failure as a notice
// after it; the waiting row opens the chat the asked Bot answers in, which shows the question and a link back.
test("a Bot's asks show in the asking chat and open their work chat", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/chats/cht_analyst")

  await expect(page.getByRole("note", { name: "Asked Finance: answered" })).toContainText(
    "What was the revenue in November?",
  )
  await expect(page.getByRole("note", { name: "Asked Finance: failed" })).toContainText(
    "Who approved the refund?",
  )
  const waiting = page.getByRole("note", { name: "Asked Finance: waiting" })
  await expect(waiting).toContainText("How many invoices are overdue?")
  await expect(page.getByRole("note", { name: "Update from the control plane" })).toHaveText([
    /Finance answered.*1\.2 billion VND/,
    /Finance could not answer.*no answer/,
  ])
  await waiting.scrollIntoViewIfNeeded()
  await shot(page, "bot-ask-rows")

  await waiting.getByRole("link", { name: "Open the chat Finance answers in" }).click()
  await expect(page).toHaveURL(/\/chats\/cht_work_3$/)
  const question = page.getByRole("note", { name: "Analyst asks: waiting" })
  await expect(question).toContainText("How many invoices are overdue?")
  await shot(page, "bot-ask-work-chat")

  await question.getByRole("link", { name: "Back to Analyst's chat" }).click()
  await expect(page).toHaveURL(/\/chats\/cht_analyst$/)
})

// Scenario: the owner has the asking chat open while the asked Bot answers. The stream sends the row again with its
// new state, so the row that said waiting says answered, with the answer after it, without a reload.
test("a waiting ask turns to answered in the open chat", async ({ page }) => {
  let settled = false
  const row = (state: "pending" | "answered") => ({
    ...analystLines[5],
    bot_ask: askCard({ ...asks[2]!, state }, "cht_work_3"),
  })
  const frame = (m: object, id?: number) =>
    `${id === undefined ? "" : `id: ${id}\n`}event: message\ndata: ${JSON.stringify(m)}\n\n`

  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/v1", "")
    const json = (body: unknown) =>
      route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) })

    if (path === "/chats/cht_analyst/stream") {
      const body = settled
        ? frame(row("answered")) +
          frame(
            {
              seq: 7,
              chat_id: "cht_analyst",
              role: "system",
              kind: "wake",
              text: "<bot_answer>",
              display_text: "Finance answered: 31 invoices",
              created_at: ago(5),
            },
            7,
          )
        : frame(analystLines[0]!, 1) + frame(row("pending"), 6)

      return route.fulfill({ status: 200, contentType: "text/event-stream", body })
    }
    if (path === "/chats/cht_analyst/messages")
      return json({ data: [], next_after: 0, has_more: false })
    if (path === "/chats/cht_analyst")
      return json(chat("cht_analyst", "analyst", "Monthly summary"))
    switch (path) {
      case "/me":
        return json({ id: "usr_1", name: "admin", kind: "owner" })
      case "/push/subscriptions":
        return json({ public_key: "BKey", data: [] })
      case "/chats":
        return json({ data: [chat("cht_analyst", "analyst", "Monthly summary")] })
      case "/bots":
        return json({ data: [bot("analyst", 0), bot("finance", 1)] })
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })

  await page.goto("/chats/cht_analyst")
  await expect(page.getByRole("note", { name: "Asked Finance: waiting" })).toBeVisible()
  await shot(page, "bot-ask-waiting-live")

  settled = true
  await expect(page.getByRole("note", { name: "Asked Finance: answered" })).toBeVisible({
    timeout: 20_000,
  })
  await expect(page.getByRole("note", { name: "Asked Finance: waiting" })).toHaveCount(0)
  await expect(page.getByText("31 invoices")).toBeVisible()
  await shot(page, "bot-ask-answered-live")
})

// Scenario (issue #2399): a long question is clamped to two lines in the ask row on desktop and phone.
test("a long question is clamped in the ask row", async ({ page }) => {
  const longQuestion =
    "Can you break down November revenue by region, compare it against the revised Q4 forecast, list every overdue enterprise invoice above 50 million VND, note which customers asked for payment-term extensions this week, and flag any credit memos still waiting on finance sign-off before the board packet goes out?"
  const longAsk: Ask = { id: "ask_long", state: "pending", question: longQuestion }
  const longLines = [
    analystLines[0]!,
    {
      seq: 2,
      chat_id: "cht_analyst",
      role: "system",
      kind: "wake",
      text: `Asked Finance: ${longQuestion}`,
      display_text: `Asked Finance: ${longQuestion}`,
      bot_ask: askCard(longAsk, "cht_work_long"),
      created_at: ago(30),
    },
  ]

  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/v1", "")
    const json = (body: unknown) =>
      route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) })

    if (path === "/chats/cht_analyst/stream") {
      return route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: longLines
          .map(
            (m) =>
              `id: ${(m as { seq: number }).seq}\nevent: message\ndata: ${JSON.stringify(m)}\n\n`,
          )
          .join(""),
      })
    }
    if (path === "/chats/cht_analyst/messages")
      return json({ data: [], next_after: 0, has_more: false })
    if (path === "/chats/cht_analyst")
      return json(chat("cht_analyst", "analyst", "Monthly summary"))
    switch (path) {
      case "/me":
        return json({ id: "usr_1", name: "admin", kind: "owner" })
      case "/push/subscriptions":
        return json({ public_key: "BKey", data: [] })
      case "/chats":
        return json({ data: [chat("cht_analyst", "analyst", "Monthly summary")] })
      case "/bots":
        return json({ data: [bot("analyst", 0), bot("finance", 1)] })
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })

  await page.goto("/chats/cht_analyst")
  const row = page.getByRole("note", { name: "Asked Finance: waiting" })
  await expect(row).toBeVisible()

  const clamped = row.getByTitle(longQuestion)
  await expect(clamped).toBeVisible()
  const overflow = await clamped.evaluate((el) => ({
    clientHeight: el.clientHeight,
    scrollHeight: el.scrollHeight,
  }))
  expect(overflow.scrollHeight).toBeGreaterThan(overflow.clientHeight)
  await shot(page, "bot-ask-long-question")
})

// Scenario (issue #2454): a question cut at two lines and a notice cut at one open in full from a toggle beside the
// text, which stays selectable; a short notice has no toggle; the Bot's page lists its work chats as Consult.
test("a cut question and notice open in full and their text stays selectable", async ({ page }) => {
  const longQuestion =
    "Can you break down November revenue by region, compare it against the revised Q4 forecast, list every overdue enterprise invoice above 50 million VND, note which customers asked for payment-term extensions this week, and flag any credit memos still waiting on finance sign-off before the board packet goes out?"
  const longError =
    "Model call failed: 429 rate limit reached for the subscription, retry after 3600 seconds; the request used 48213 tokens of the 40000 allowed per minute and was not queued"
  const notice = (seq: number, kind: string, text: string) => ({
    seq,
    chat_id: "cht_analyst",
    role: "system",
    kind,
    text,
    display_text: text,
    created_at: ago(40 - seq),
  })
  await fakeServer(page, {
    lines: {
      cht_analyst: [
        analystLines[0]!,
        {
          ...notice(2, "wake", `Asked Finance: ${longQuestion}`),
          bot_ask: askCard(
            { id: "ask_long", state: "pending", question: longQuestion },
            "cht_work_3",
          ),
        },
        notice(3, "failed", longError),
        notice(4, "wake", "Finance answered: 31 invoices"),
      ],
    },
  })
  await page.goto("/chats/cht_analyst")

  const row = page.getByRole("note", { name: "Asked Finance: waiting" })
  const question = row.getByTitle(longQuestion)
  const clampedHeight = (await question.boundingBox())!.height
  await shot(page, "bot-ask-collapsed")

  // The text is not inside a button, so a drag over it selects it.
  await expect(row.locator("button", { has: question })).toHaveCount(0)
  await question.dblclick()
  expect(
    await page.evaluate<number>('(document.getSelection()?.toString() ?? "").length'),
  ).toBeGreaterThan(0)

  await row.getByRole("button", { name: "Show more" }).click()
  await expect(row.getByRole("button", { name: "Show less" })).toHaveAttribute(
    "aria-expanded",
    "true",
  )
  expect((await row.getByText(longQuestion).boundingBox())!.height).toBeGreaterThan(clampedHeight)
  await shot(page, "bot-ask-expanded")
  await row.getByRole("button", { name: "Show less" }).click()
  await expect(row.getByRole("button", { name: "Show more" })).toBeVisible()

  const failed = page.getByRole("note", { name: "Notice" })
  const detail = failed.getByText("429 rate limit", { exact: false })
  await expect(failed.locator("button", { has: detail })).toHaveCount(0)
  await detail.dblclick()
  expect(
    await page.evaluate<number>('(document.getSelection()?.toString() ?? "").length'),
  ).toBeGreaterThan(0)
  const cut = (await detail.boundingBox())!.height
  await failed.getByRole("button", { name: "Show the whole notice" }).click()
  expect((await detail.boundingBox())!.height).toBeGreaterThan(cut)
  await failed.scrollIntoViewIfNeeded()
  await shot(page, "bot-notice-expanded")

  const short = page.getByRole("note", { name: "Update from the control plane" })
  await expect(short).toContainText("31 invoices")
  await expect(short.getByRole("button")).toHaveCount(0)
})

test("the Bot's page lists its work chats as Consult, apart from Other chats", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/bots/finance")

  const consult = page.getByRole("list", { name: "Consult" })
  await expect(consult).toContainText("Asked by Analyst: How many invoices are overdue?")
  await expect(page.getByRole("heading", { name: "Consult" })).toBeVisible()
  await expect(page.getByRole("heading", { name: "Other chats" })).toHaveCount(0)
  await page.getByRole("heading", { name: "Consult" }).scrollIntoViewIfNeeded()
  await shot(page, "bot-consult-chats")
})

// Scenario (issue #2454): the asked Bot's main chat shows who asked it what, links the chat it answers in, and
// "Forward to the main chat" puts the question and the answer in the composer, unsent, for the owner to send.
test("the asked Bot's main chat shows the ask and forwards it to the composer", async ({
  page,
}) => {
  await fakeServer(page)
  await page.goto("/chats/cht_finance")

  const notice = page.getByRole("note", { name: "Analyst asked Finance: answered" })
  await expect(notice).toContainText("What was the revenue in November?")
  await expect(notice.getByRole("link", { name: "Open the chat Finance answers in" })).toBeVisible()
  await shot(page, "bot-ask-notice")

  await notice.getByRole("button", { name: "Forward to the main chat" }).click()
  await expect(page.getByRole("textbox").last()).toHaveValue(
    "Analyst asked Finance: What was the revenue in November?\n\nFinance's answer: 1.2 billion VND",
  )
  await notice.getByRole("button", { name: "Forwarded" }).click({ force: true })
  await expect(page.getByRole("textbox").last()).toHaveValue(
    "Analyst asked Finance: What was the revenue in November?\n\nFinance's answer: 1.2 billion VND",
  )
  await shot(page, "bot-ask-forwarded")
})

// Scenario (issue #2454): the Bots are read after the chat's lines, so the row first names a Bot by its id and later by
// its long name; the question then runs past two lines and gets its toggle.
test("a question that grows when the Bot names arrive gets its Show more", async ({ page }) => {
  const longName = `Finance ${"desk ".repeat(50)}`.trim()
  // Two lines with the id, so the clamped box keeps its height when the long name pushes the text past them.
  const wide = (page.viewportSize()?.width ?? 0) > 600
  const question = wide
    ? "What was the revenue in November, by region, against the revised Q4 forecast, and which invoices are still open?"
    : "What was the November revenue, by region, against the plan?"
  await fakeServer(page, {
    botsDelay: 4000,
    names: { finance: longName },
    lines: {
      cht_analyst: [
        {
          seq: 2,
          chat_id: "cht_analyst",
          role: "system",
          kind: "wake",
          text: `Asked finance: ${question}`,
          display_text: `Asked finance: ${question}`,
          bot_ask: askCard({ id: "ask_late", state: "pending", question }, "cht_work_3"),
          created_at: ago(30),
        },
      ],
    },
  })
  await page.goto("/chats/cht_analyst")

  const row = page.getByRole("note", { name: /^Asked .*: waiting$/ })
  await expect(row).toContainText(question)
  await expect(row).not.toContainText("desk")
  await expect(row.getByRole("button", { name: "Show more" })).toHaveCount(0)
  await expect(row).toContainText("desk", { timeout: 15_000 })
  await expect(row.getByRole("button", { name: "Show more" })).toBeVisible()
})

// Scenario (issue #2454, follow-ups): the owner forwards a waiting question, the answer arrives, and "Forward to the
// main chat" is offered again for the answer only, so the question is not in the draft twice. A forwarded question
// that fails is not offered again. A notice with nothing to offer draws no action row.
const noticeLine = (
  state: "pending" | "answered" | "failed",
  chat = "cht_finance",
  work = "cht_work_1",
) => ({
  seq: 11,
  chat_id: chat,
  role: "system",
  kind: "wake",
  text: "Analyst asked Finance: What was the revenue in November?",
  display_text: "Analyst asked Finance: What was the revenue in November?",
  bot_ask: {
    ...askCard({ id: "ask_f", state, question: "What was the revenue in November?" }, work),
    ...(state === "answered" ? { answer: "1.2 billion VND" } : {}),
  },
  created_at: ago(800),
})

test("a forwarded waiting question can be followed by its answer, once", async ({ page }) => {
  const lines = { cht_finance: [noticeLine("pending")] as object[] }
  await fakeServer(page, { lines })
  await page.goto("/chats/cht_finance")

  const note = (state: string) =>
    page.getByRole("note", { name: `Analyst asked Finance: ${state}` })
  await note("waiting").getByRole("button", { name: "Forward to the main chat" }).click()
  await expect(note("waiting").getByRole("button", { name: "Forwarded" })).toBeDisabled()
  await shot(page, "bot-ask-forwarded-waiting")

  lines.cht_finance.splice(0, 1, noticeLine("answered"))
  await expect(note("answered")).toBeVisible({ timeout: 20_000 })
  await shot(page, "bot-ask-answered-after-forward")

  await note("answered").getByRole("button", { name: "Forward to the main chat" }).click()
  await expect(page.getByRole("textbox").last()).toHaveValue(
    "Analyst asked Finance: What was the revenue in November?\n\nFinance's answer: 1.2 billion VND",
  )
  await shot(page, "bot-ask-answer-added")
})

test("a forwarded waiting question that fails is not offered again", async ({ page }) => {
  const lines = { cht_finance: [noticeLine("pending")] as object[] }
  await fakeServer(page, { lines })
  await page.goto("/chats/cht_finance")

  await page
    .getByRole("note", { name: "Analyst asked Finance: waiting" })
    .getByRole("button", { name: "Forward to the main chat" })
    .click()
  lines.cht_finance.splice(0, 1, noticeLine("failed"))
  const failed = page.getByRole("note", { name: "Analyst asked Finance: failed" })
  await expect(failed).toBeVisible({ timeout: 20_000 })
  await expect(failed.getByRole("button", { name: "Forwarded" })).toBeDisabled()
  await shot(page, "bot-ask-forwarded-failed")
})

test("a notice with nothing to offer draws no action row", async ({ page }) => {
  await fakeServer(page, {
    chats: [chat("cht_other_finance", "finance", "Other")],
    lines: { cht_other_finance: [noticeLine("failed", "cht_other_finance", "")] },
  })
  await page.goto("/chats/cht_other_finance")

  const failed = page.getByRole("note", { name: "Analyst asked Finance: failed" })
  await expect(failed).toBeVisible()
  await expect(failed.getByRole("button")).toHaveCount(0)
  await expect(failed.getByRole("link")).toHaveCount(0)
  await shot(page, "bot-ask-no-actions")
})

// Scenario (issue #2454, follow-up): the owner forwards a waiting question, clears the draft, and forwards again
// when the answer arrives: the question is no longer in the draft, so it comes with the answer.
test("forwarding the answer after the draft was cleared brings the question too", async ({
  page,
}) => {
  const lines = { cht_finance: [noticeLine("pending")] as object[] }
  await fakeServer(page, { lines })
  await page.goto("/chats/cht_finance")

  const note = (state: string) =>
    page.getByRole("note", { name: `Analyst asked Finance: ${state}` })
  await note("waiting").getByRole("button", { name: "Forward to the main chat" }).click()
  const draft = page.getByRole("textbox").last()
  await expect(draft).toHaveValue("Analyst asked Finance: What was the revenue in November?")
  await draft.fill("")
  await expect(draft).toHaveValue("")

  lines.cht_finance.splice(0, 1, noticeLine("answered"))
  await expect(note("answered")).toBeVisible({ timeout: 20_000 })
  await note("answered").getByRole("button", { name: "Forward to the main chat" }).click()
  await expect(page.getByRole("textbox").last()).toHaveValue(
    "Analyst asked Finance: What was the revenue in November?\n\nFinance's answer: 1.2 billion VND",
  )
})

// Scenario (issue #2454, follow-up): in a chat of more than 60 items the list draws only the rows in view; the
// notice scrolled out and back still says Forwarded.
test("a forwarded notice stays Forwarded after the list scrolls it out and back", async ({
  page,
}) => {
  const many = Array.from({ length: 80 }, (_, i) => ({
    seq: 100 + i,
    chat_id: "cht_finance",
    role: "coordinator",
    text: `Line ${i}`,
    created_at: ago(700 - i),
  }))
  await fakeServer(page, { lines: { cht_finance: [noticeLine("pending"), ...many] } })
  await page.goto("/chats/cht_finance")

  const scrollTo = (top: boolean) =>
    page.getByRole("log").evaluate((el, top) => {
      const box = el.querySelector('[class*="overflow-anchor"]') ?? el
      Object.assign(box, { scrollTop: top ? 0 : box.scrollHeight })
    }, top)
  const forwardButton = page.getByRole("button", { name: "Forward to the main chat" })
  await expect(async () => {
    await scrollTo(true)
    await forwardButton.click({ timeout: 1000 })
  }).toPass()
  await expect(page.getByRole("button", { name: "Forwarded" })).toBeVisible()

  await scrollTo(false)
  await expect(page.getByRole("button", { name: "Forwarded" })).toHaveCount(0)
  await expect(async () => {
    await scrollTo(true)
    await expect(page.getByRole("button", { name: "Forwarded" })).toBeVisible({ timeout: 1000 })
  }).toPass()
  await shot(page, "bot-ask-forwarded-after-scroll")
})
