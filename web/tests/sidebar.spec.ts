import { expect, test, type Page } from "@playwright/test"

import { openMenu } from "./menu.js"
import { shot } from "./shot.js"

// The sidebar's Bots (issue #361), built, against a fake client API: a row a Bot that opens its main chat (issue
// #471), as OpenMausBot's sidebar with its threads hidden, in the one order the owner sets by dragging (issue #470),
// with its departments under the main Bot (issue #471). A phone shows them in the drawer behind ≡ (issue #604), in
// the order, without dragging.

const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString()

// Each Bot's main chat (issue #471): coordinator's is not its newest, researcher's is not the one that waits on the
// owner, and writer has none.
const mainChats: Record<string, string> = {
  coordinator: "cht_2",
  researcher: "cht_5",
  reporter: "cht_6",
}

const bot = (name: string, position: number) => ({
  id: name,
  ...(mainChats[name] && { main_chat: mainChats[name] }),
  main: name === "coordinator",
  name,
  position,
  instructions: "",
  memory: "",
  memory_limit: 2200,
  skills: [],
  skills_off: [],
  tools: [],
  tools_off: [],
  connections: { limited: false, names: [] },
  workers: { limited: false, names: [] },
  bots: { limited: true, names: [] },
  scopes: {},
  created_at: ago(86400),
  updated_at: ago(86400),
})

const chat = (id: string, name: string, title: string, updated: number, m: object = {}) => ({
  id,
  title,
  bot: name,
  working: false,
  coordinator: true,
  created_at: ago(updated + 600),
  updated_at: ago(updated),
  ...m,
})

const chats = [
  chat("cht_1", "coordinator", "Add a /health page", 30, { working: true }),
  chat("cht_2", "coordinator", "Fix the header layout", 7200, {
    last_line: "Moved the menu under the logo",
  }),
  chat("cht_3", "coordinator", "Old release notes", 3 * 86400),
  chat("cht_4", "researcher", "Send the invoice reply", 600),
  chat("cht_5", "researcher", "Compare the gateways", 86400),
  chat("cht_6", "reporter", "Weekly usage summary", 5 * 3600),
]

// What researcher asked to send waits for the owner.
const held = {
  id: "apr_1",
  integration: "google",
  label: "work",
  action: "gmail.send",
  action_name: "Send mail",
  asked_by: "researcher",
  chat_id: "cht_4",
  title: "Send mail: minh@example.com",
  payload: [],
  status: "pending",
  used: false,
  created_at: ago(600),
}

// The work of the Bots' Runs (issue #2674): a Run of coordinator's main chat with a worker asking the owner, one at
// work, one waiting for a machine and one done.
const workRun = {
  id: "run_1",
  objective: "Add Google login",
  status: "open",
  created_by: "pi",
  chat_id: "cht_2",
  bot: "coordinator",
  created_at: ago(900),
  updated_at: ago(60),
}
const workTask = (id: string, position: number, spec: string, status: string, m: object = {}) => ({
  id,
  run_id: workRun.id,
  position,
  profile: "implementer",
  kind: "broad",
  spec,
  status,
  failure_count: 0,
  created_at: ago(900),
  updated_at: ago(60 * position),
  ...m,
})
const workTasks = [
  workTask("tsk_ask", 1, "Pick the chart library", "running", {
    latest_dispatch: {
      id: "dsp_ask",
      task_id: "tsk_ask",
      node_id: "nod_1",
      status: "running",
      epoch: 1,
      created_at: ago(600),
      updated_at: ago(120),
      started_at: ago(600),
      activity: "Read: package.json",
    },
  }),
  workTask("tsk_run", 2, "Add Google login to the web client", "running", {
    latest_dispatch: {
      id: "dsp_run",
      task_id: "tsk_run",
      node_id: "nod_1",
      status: "running",
      epoch: 1,
      created_at: ago(300),
      updated_at: ago(5),
      started_at: ago(192),
      activity: "Bash: go test ./internal/auth/...",
    },
  }),
  workTask("tsk_queued", 3, "Write the release notes", "ready", {
    waiting_reason: "nodes_full",
  }),
  workTask("tsk_done", 4, "Remove the old branches", "succeeded"),
]
const asked = {
  id: "qst_1",
  dispatch_id: "dsp_ask",
  task_id: "tsk_ask",
  run_id: workRun.id,
  mode: "wait",
  addressed_to: "owner",
  text: "Recharts or Chart.js?",
  options: [{ label: "Recharts" }, { label: "Chart.js" }],
  status: "open",
  created_at: ago(120),
}
// A Run of the same chat that finished an hour ago: its worker still lists, done, and opens the ended Run's strip.
const oldRun = {
  ...workRun,
  id: "run_old",
  objective: "Clean the old logs",
  status: "finished",
  updated_at: ago(3600),
}
const oldTask = {
  ...workTask("tsk_old", 1, "Clean the old logs", "succeeded"),
  run_id: oldRun.id,
  updated_at: ago(3600),
}
const busy = { runs: [workRun, oldRun], tasks: [...workTasks, oldTask], questions: [asked] }
const idle = { runs: [], tasks: [], questions: [] }

// fakeServer answers as the control plane; the Bots' order and departments are kept across reloads, and every order
// the page sends is returned.
async function fakeServer(page: Page, list = chats, approvals = [held], work: typeof busy = idle) {
  const listed: (ReturnType<typeof bot> & { department?: string })[] = [
    "coordinator",
    "researcher",
    "reporter",
    "writer",
  ].map(bot)
  const departments: { id: string; name: string; position: number }[] = []
  const orders: string[][] = []

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    // The server's reorder (orchestration/bots.go, ReorderBots): the Bots named take the places they held together.
    if (path === "/bots/order" && request.method() === "PUT") {
      const ids: string[] = request.postDataJSON().bot_ids
      orders.push(ids)
      const byPlace = [...listed].sort((a, b) => a.position - b.position)
      const slots = byPlace.flatMap((b, i) => (ids.includes(b.id) ? [i] : []))
      slots.forEach((slot, i) => (byPlace[slot] = listed.find((b) => b.id === ids[i])!))
      byPlace.forEach((b, i) => (b.position = i))

      return json({ bot_ids: byPlace.map((b) => b.id) })
    }
    const patched = listed.find((b) => path === `/bots/${b.id}`)
    if (patched && request.method() === "GET") return json(patched)
    if (patched && request.method() === "PATCH") {
      const department: string = request.postDataJSON().department
      if (department) patched.department = department
      else delete patched.department

      return json(patched)
    }
    // The server's departments (orchestration/departments.go): a new one goes last with its Bots; a removed one
    // sends its Bots back to none.
    if (path === "/departments" && request.method() === "POST") {
      const body = request.postDataJSON()
      if (departments.some((d) => d.name === body.name))
        return json({ message: `another department is named "${body.name}"` }, 409)
      const made = {
        id: `dep_${departments.length}`,
        name: body.name,
        position: departments.length,
      }
      departments.push(made)
      for (const id of body.bot_ids ?? []) listed.find((b) => b.id === id)!.department = made.id

      return json(made, 201)
    }
    const department = departments.find((d) => path === `/departments/${d.id}`)
    if (department && request.method() === "PATCH") {
      department.name = request.postDataJSON().name

      return json(department)
    }
    if (department && request.method() === "DELETE") {
      departments.splice(departments.indexOf(department), 1)
      departments.forEach((d, i) => (d.position = i))
      for (const b of listed) if (b.department === department.id) delete b.department

      return route.fulfill({ status: 204 })
    }
    if (path === "/departments") return json({ data: departments })

    const runOf = work.runs.find((r) => path === `/runs/${r.id}`)
    if (runOf) return json({ ...runOf, tasks: work.tasks.filter((t) => t.run_id === runOf.id) })
    const taskOf = work.tasks.find((t) => path === `/tasks/${t.id}`)
    if (taskOf) return json(taskOf)

    const open = list.find((c) => path.startsWith(`/chats/${c.id}`))
    if (open && path.endsWith("/stream")) {
      const said = {
        seq: 1,
        chat_id: open.id,
        role: "owner",
        text: `about ${open.title}`,
        created_at: open.created_at,
      }

      return route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: `id: 1\nevent: message\ndata: ${JSON.stringify(said)}\n\n`,
      })
    }
    if (open && path.endsWith("/messages"))
      return json({ data: [], next_after: 0, has_more: false })
    if (open && path === `/chats/${open.id}`) return json(open)

    switch (path) {
      case "/me":
        return json({ id: "usr_1", name: "admin", kind: "owner" })
      case "/chats":
        return json({ data: list })
      case "/bots":
        return json({ data: listed })
      case "/approvals":
        return json({ data: approvals })
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/tasks":
        return json({ data: work.tasks, runs: work.runs, after: 0 })
      case "/runs":
        return json({ data: work.runs })
      case "/questions":
        return json({ data: work.questions })
      default:
        return json({ data: [] })
    }
  })

  return orders
}

const bots = (page: Page) => page.getByRole("navigation", { name: "Bots" })
const botRow = (page: Page, name: string) =>
  bots(page).getByRole("link", { name: new RegExp(`^${name}`) })
const botNames = (page: Page) =>
  bots(page).getByRole("link", { name: /^(coordinator|researcher|reporter|writer) / })
const departmentNames = (page: Page, name: string) =>
  bots(page)
    .getByRole("region", { name })
    .getByRole("link", { name: /^(researcher|reporter|writer) / })
const actionsOf = async (page: Page, name: string) => {
  await botRow(page, name).hover()
  await bots(page)
    .getByRole("button", { name: `Actions for ${name}` })
    .click()
}

// The list is on screen for the picture: a phone shows it in the drawer, below the places.
async function showList(page: Page) {
  await bots(page).scrollIntoViewIfNeeded()
}

// Scenario: the owner sees every Bot in his order, the main one first, each one row with no list of chats under it
// (issue #471): its main chat's last line, what it is doing, and a Bot without a main chat says so. A Bot's row opens
// its main chat, not its newest; the row of a Bot one of whose other chats waits on him says Needs you and opens
// that chat; a Bot with no main chat opens New chat with it picked.
test("the sidebar lists the Bots, each opening its main chat", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/chats/cht_2")
  await openMenu(page)

  // Inbox sits at the top of Places, general New chat is removed (#2156), and secondary places live in More.
  await expect(page.getByRole("link", { name: "New chat" })).toHaveCount(0)
  await expect(page.getByRole("navigation", { name: "Places" }).getByRole("link")).toHaveText([
    "Inbox",
  ])
  const moreToggle = page.getByRole("button", { name: /^More(\s+\d+)?$/ })
  await moreToggle.click()
  await expect(page.getByRole("navigation", { name: "More" }).getByRole("link")).toHaveText([
    "Team",
    "Routines",
    "Meetings",
    "Studio",
    "Bots",
  ])
  await moreToggle.click()

  await expect(botRow(page, "coordinator")).toContainText("Working…")
  await expect(bots(page).getByTestId("working-ring")).toHaveCount(1)
  await expect(botRow(page, "researcher")).toContainText("Needs you")
  await expect(bots(page).getByTestId("needs-you-dot")).toHaveCount(1)
  await expect(botRow(page, "reporter")).toContainText("Weekly usage summary")
  await expect(botRow(page, "writer")).toContainText("No chat yet")
  await expect(botNames(page)).toHaveText([/coordinator/, /researcher/, /reporter/, /writer/])
  // No chevron, no list of chats, no Show all and no New chat on a row.
  await expect(bots(page).getByRole("button", { name: /chats of|New chat with/ })).toHaveCount(0)
  await expect(bots(page).getByRole("list")).toHaveCount(0)
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
  await showList(page)
  await shot(page, "sidebar-bots")

  await botRow(page, "coordinator").click()
  await expect(page).toHaveURL(/\/chats\/cht_2$/)
  await expect(page.getByText("about Fix the header layout")).toBeVisible()
  // Clicking the active Bot's header chip opens its inline inspector drawer, with a link to the full page
  // (issue #2180; Rakazo chat-header.tsx:70-99).
  await page.getByRole("button", { name: "coordinator settings" }).click()
  const botDrawer = page.getByRole("dialog", { name: "coordinator" })
  await expect(botDrawer).toBeVisible()
  await expect(page).toHaveURL(/\/chats\/cht_2$/)
  await botDrawer.getByRole("link", { name: /open full page/i }).click()
  await expect(page).toHaveURL(/\/bots\/coordinator$/)
  await page.goBack()
  await expect(page).toHaveURL(/\/chats\/cht_2$/)

  await openMenu(page)
  await botRow(page, "researcher").click()
  await expect(page).toHaveURL(/\/chats\/cht_4$/)
  await expect(page.getByText("about Send the invoice reply")).toBeVisible()
  await openMenu(page)
  await showList(page)
  await shot(page, "sidebar-needs-you")

  await botRow(page, "writer").click()
  await expect(page).toHaveURL(/\/\?bot=writer$/)
})

// Scenario: the owner sorts his Bots into departments (issue #471), as OpenMausBot's "Move to department": from
// reporter's menu he makes the department VMAP with it, which lists it under the main Bot and stays after a reload;
// he moves researcher into it from the same menu; a second department with the same name is refused and says why;
// he folds VMAP, whose header then counts the Bot that needs him; he renames it and deletes it, and its Bots go back
// to the list in their places. The main Bot's menu has no Move. A phone does the same from the same menus.
test("Bots are sorted into departments from their row's menu", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/")
  await openMenu(page)

  await actionsOf(page, "reporter")
  await expect(page.getByRole("menuitem", { name: "Delete chat" })).toBeVisible()
  await page.getByRole("menuitem", { name: "Move to department" }).click()
  await shot(page, "sidebar-bot-menu")
  await page.getByRole("menuitem", { name: "New department…" }).click()
  await page.getByRole("textbox", { name: "Name" }).fill("VMAP")
  await shot(page, "sidebar-new-department")
  await page.getByRole("button", { name: "Make" }).click()

  await expect(departmentNames(page, "VMAP")).toHaveText([/reporter/])
  await expect(botNames(page)).toHaveText([/coordinator/, /reporter/, /researcher/, /writer/])

  await page.reload()
  await openMenu(page)
  await expect(departmentNames(page, "VMAP")).toHaveText([/reporter/])

  await actionsOf(page, "researcher")
  await page.getByRole("menuitem", { name: "Move to department" }).click()
  await page.getByRole("menuitem", { name: "VMAP" }).click()
  await expect(departmentNames(page, "VMAP")).toHaveText([/researcher/, /reporter/])
  await showList(page)
  await page.mouse.move(0, 0)
  await shot(page, "sidebar-department")

  await actionsOf(page, "writer")
  await page.getByRole("menuitem", { name: "Move to department" }).click()
  await page.getByRole("menuitem", { name: "New department…" }).click()
  await page.getByRole("textbox", { name: "Name" }).fill("VMAP")
  await page.getByRole("button", { name: "Make" }).click()
  await expect(page.getByRole("dialog", { name: "New department" })).toContainText(
    "another department is named",
  )
  await page.getByRole("button", { name: "Cancel" }).click()

  // The main Bot's menu holds New chat, Set as main chat, and Delete chat, and no Move.
  await actionsOf(page, "coordinator")
  await expect(page.getByRole("menuitem", { name: "Move to department" })).toHaveCount(0)
  await expect(page.getByRole("menuitem", { name: "New chat" })).toBeVisible()
  await expect(page.getByRole("menuitem", { name: "Delete chat" })).toBeVisible()
  await page.keyboard.press("Escape")

  await bots(page).getByRole("button", { name: "Collapse VMAP" }).click()
  await expect(departmentNames(page, "VMAP")).toHaveCount(0)
  await expect(bots(page).getByTestId("department-needs-you")).toHaveText(/1/)
  await showList(page)
  await page.mouse.move(0, 0)
  await shot(page, "sidebar-department-folded")
  await bots(page).getByRole("button", { name: "Expand VMAP" }).click()

  await bots(page).getByRole("region", { name: "VMAP" }).hover()
  await bots(page).getByRole("button", { name: "Actions for department VMAP" }).click()
  await page.getByRole("menuitem", { name: "Rename…" }).click()
  await page.getByRole("textbox", { name: "Name" }).fill("Maps")
  await page.getByRole("button", { name: "Rename" }).click()
  await expect(departmentNames(page, "Maps")).toHaveText([/researcher/, /reporter/])

  await bots(page).getByRole("region", { name: "Maps" }).hover()
  await bots(page).getByRole("button", { name: "Actions for department Maps" }).click()
  await page.getByRole("menuitem", { name: "Delete department" }).click()
  await page.getByRole("button", { name: "Delete" }).click()
  await expect(bots(page).getByRole("region", { name: "Maps" })).toHaveCount(0)
  await expect(botNames(page)).toHaveText([/coordinator/, /researcher/, /reporter/, /writer/])
})

// Scenario: the owner drags writer by its avatar above researcher, then moves reporter down with the keyboard; the
// page sends only the Bots it moves, and the order is the same after a reload. The main Bot stays first and has no
// handle. A phone shows the order without a handle.
test("Bots are reordered by their avatar, with the mouse or the keyboard", async ({
  page,
  isMobile,
}) => {
  const orders = await fakeServer(page)
  await page.goto("/")
  await openMenu(page)
  await expect(botNames(page)).toHaveCount(4)
  await expect(bots(page).getByRole("button", { name: "Move coordinator" })).toHaveCount(0)

  if (isMobile) {
    await expect(bots(page).getByRole("button", { name: /^Move / })).toHaveCount(0)
    return
  }

  const handle = bots(page).getByRole("button", { name: "Move writer" })
  const target = (await botRow(page, "researcher").boundingBox())!
  await handle.hover()
  await shot(page, "sidebar-grabber")
  await page.mouse.down()
  await page.mouse.move(target.x + 40, target.y + 4, { steps: 12 })
  await shot(page, "sidebar-dragging")
  await page.mouse.up()

  await expect(botNames(page)).toHaveText([/coordinator/, /writer/, /researcher/, /reporter/])
  expect(orders).toEqual([["writer", "researcher", "reporter"]])

  const researcher = bots(page).getByRole("button", { name: "Move researcher" })
  await researcher.focus()
  await page.keyboard.press("Space")
  await expect(researcher).toHaveAttribute("aria-pressed", "true")
  // dnd-kit listens for the arrows a moment after the pick-up, and says each step in its live region, as a screen
  // reader hears it: the arrow is pressed until it says the move.
  const movedOver = page.getByText(
    "Draggable item researcher was moved over droppable area reporter.",
  )
  await expect(async () => {
    if ((await movedOver.count()) === 0) await page.keyboard.press("ArrowDown")
    await expect(movedOver).toBeAttached({ timeout: 500 })
  }).toPass()
  await page.keyboard.press("Space")
  await expect(botNames(page)).toHaveText([/coordinator/, /writer/, /reporter/, /researcher/])
  expect(orders.at(-1)).toEqual(["writer", "reporter", "researcher"])

  await page.reload()
  await openMenu(page)
  await expect(botNames(page)).toHaveText([/coordinator/, /writer/, /reporter/, /researcher/])
})

// Scenario: a Bot's row still carries its main chat to the grid when dragged by its name (issue #235, #471): only
// its avatar moves it in the order.
test("a Bot's row is still dragged to the grid", async ({ page, isMobile }) => {
  test.skip(isMobile, "a phone shows one chat: there is no grid")

  const orders = await fakeServer(page)
  await page.goto("/chats/cht_1")
  await expect(page.getByText("about Add a /health page")).toBeVisible()

  const main = (await page.getByRole("main").boundingBox())!
  await botRow(page, "reporter").getByText("reporter", { exact: true }).hover()
  await page.mouse.down()
  await page.mouse.move(main.x + main.width * 0.97, main.y + main.height * 0.5, { steps: 12 })
  await expect(page.getByTestId("grid-ghost")).toBeVisible()
  await page.mouse.up()

  await expect(page).toHaveURL(/\/grid$/)
  expect(orders).toEqual([])
})

// Scenario: the owner has coordinator's main chat open when its Bot answers (issue #471): the row's last line
// follows the answer without a reload, as the chats are read again when a line comes.
test("a Bot's row shows its main chat's newest line as the Bot answers", async ({ page }) => {
  await fakeServer(page)
  let listed = 0
  let replied = false
  // Registered after fakeServer, so these answer first: the list, with the line the answer leaves; the chat's
  // stream, which answers once the list was read.
  await page.route("**/api/v1/chats", async (route) => {
    listed++
    const now = chats.map((c) => {
      if (c.id === "cht_1") return { ...c, working: false }
      if (c.id === "cht_2" && replied) return { ...c, last_line: "The menu is under the logo now" }
      return c
    })
    await route.fulfill({ contentType: "application/json", body: JSON.stringify({ data: now }) })
  })
  await page.route("**/api/v1/chats/cht_2/stream*", async (route) => {
    if (replied) {
      return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
    }
    await expect.poll(() => listed).toBeGreaterThan(0)
    replied = true
    const answer = {
      seq: 2,
      chat_id: "cht_2",
      role: "coordinator",
      text: "The menu is under the logo now",
      created_at: new Date().toISOString(),
    }
    await route.fulfill({
      status: 200,
      contentType: "text/event-stream",
      body: `id: 2\nevent: message\ndata: ${JSON.stringify(answer)}\n\n`,
    })
  })

  await page.goto("/chats/cht_2")
  await expect(page.getByText("The menu is under the logo now").first()).toBeVisible()
  await openMenu(page)
  await expect(botRow(page, "coordinator")).toContainText("The menu is under the logo now")
})

// Scenario (issue #2674): the owner follows coordinator's workers from the sidebar. Folded, its row counts the
// worker that asks him and the one at work; unfolded, the asking one comes first, the one at work says what it does
// now and never for how long, the queued one says it waits, and the finished one is last. A worker opens its Run's
// chat with its Task open, and the Run's strip opens above the composer.
test("a Bot's row unfolds to what its workers do", async ({ page }) => {
  await fakeServer(page, chats, [held], busy)
  await page.goto("/chats/cht_5")
  await openMenu(page)

  const fold = bots(page).getByRole("button", {
    name: "Show the 5 workers of coordinator: 1 needs you, 1 running",
  })
  await expect(fold).toHaveAttribute("aria-expanded", "false")
  await expect(bots(page).getByRole("list", { name: "Workers of coordinator" })).toHaveCount(0)
  await showList(page)
  await shot(page, "sidebar-workers-folded")

  await fold.click()
  const list = bots(page).getByRole("list", { name: "Workers of coordinator" })
  await expect(list.getByRole("link")).toHaveText([
    /Pick the chart library.*Waiting for you/,
    /Add Google login to the web client.*Bash: go test \.\/internal\/auth\/\.\.\./,
    /Write the release notes.*Waiting: every machine that can run it is busy/,
    /Remove the old branches/,
    /Clean the old logs/,
  ])
  // The worker that asks says so, not the tool it ran before it asked.
  await expect(
    list.getByRole("link", { name: /^Open Task Pick the chart library/ }),
  ).not.toContainText("Read: package.json")
  await expect(list).not.toContainText(/\d+m \d+s|Running \d/)
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
  await shot(page, "sidebar-workers")

  await list.getByRole("link", { name: /^Open Task Add Google login/ }).click()
  await expect(page).toHaveURL(/\/chats\/cht_2\?task=tsk_run$/)
  const panel = page.getByRole("dialog", { name: "Add Google login to the web client" })
  await expect(panel).toBeVisible()
  await shot(page, "sidebar-workers-opened")
  await panel.getByRole("button", { name: "Close" }).click()
  await expect(panel).toHaveCount(0)
  await expect(
    page.getByRole("list", { name: "Runs of this chat" }).getByRole("button", {
      name: /^Open Task Add Google login/,
    }),
  ).toBeVisible()
  await shot(page, "sidebar-workers-strip")

  // A worker of the Run that finished opens that Run's strip too.
  await openMenu(page)
  await bots(page)
    .getByRole("list", { name: "Workers of coordinator" })
    .getByRole("link", { name: /^Open Task Clean the old logs/ })
    .click()
  await expect(page).toHaveURL(/\/chats\/cht_2\?task=tsk_old$/)
  await page
    .getByRole("dialog", { name: "Clean the old logs" })
    .getByRole("button", { name: "Close" })
    .click()
  await expect(
    page.getByRole("list", { name: "Runs of this chat" }).getByRole("button", {
      name: /^Open Task Clean the old logs/,
    }),
  ).toBeVisible()
  await shot(page, "sidebar-workers-ended")
})

// Scenario (issue #3098): the machines large enough for a queued Task are full and a free one is too small for it. Its
// row and its panel say so, rather than that every machine is busy, and the sentence fits a phone.
test("a Task too large for the free machine says the large ones are busy", async ({ page }) => {
  const words =
    "Waiting: the machines large enough for its memory are busy; the free ones are too small"
  const phone = (page.viewportSize()?.width ?? 1280) < 768
  await page.setViewportSize(phone ? { width: 390, height: 844 } : { width: 1440, height: 900 })
  const queued = workTasks.map((t) =>
    t.id === "tsk_queued" ? { ...t, waiting_reason: "large_nodes_full" } : t,
  )
  await fakeServer(page, chats, [held], { ...busy, tasks: queued })
  await page.goto("/chats/cht_5")
  await openMenu(page)
  await showList(page)
  await bots(page)
    .getByRole("button", { name: /^Show the 5 workers of coordinator/ })
    .click()
  await expect(
    bots(page).getByRole("link", { name: /^Open Task Write the release notes/ }),
  ).toContainText(words)
  await shot(page, "large-nodes-full-sidebar")

  await page.goto("/chats/cht_5?task=tsk_queued")
  const panel = page.getByRole("dialog", { name: "Write the release notes" })
  await expect(panel.getByText(words)).toBeVisible()
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
  await shot(page, "large-nodes-full-task")
})

// Scenario (issue #2783): a Bot's workers start folded, and its row has one chevron, the thread peek's; the count
// folds the workers. Opening a Task shows its Bot's workers while it is open, and a reload folds them again.
test("a Bot's workers start folded and a Task opened does not keep them unfolded", async ({
  page,
}) => {
  await fakeServer(page, chats, [held], busy)
  await page.goto("/chats/cht_5")
  await openMenu(page)
  await showList(page)

  const row = botRow(page, "coordinator")
  await expect(bots(page).getByRole("list", { name: "Workers of coordinator" })).toHaveCount(0)
  await expect(bots(page).locator('[data-bot-threads-peek="coordinator"]')).toHaveCount(1)
  await expect(bots(page).locator("svg.lucide-chevron-right")).toHaveCount(
    await bots(page).locator("[data-bot-threads-peek]").count(),
  )
  await shot(page, "sidebar-2783-folded")

  await bots(page)
    .getByRole("button", { name: /^Show the 5 workers of coordinator/ })
    .click()
  await expect(bots(page).getByRole("list", { name: "Workers of coordinator" })).toBeVisible()
  await shot(page, "sidebar-2783-unfolded")

  await page.evaluate(() => localStorage.removeItem("hypomnema.sidebar.open-bot-workers"))
  await page.goto("/chats/cht_2?task=tsk_run")
  const panel = page.getByRole("dialog", { name: "Add Google login to the web client" })
  await expect(panel).toBeVisible()
  // The modal dialog hides the sidebar from the ARIA tree, so wait on the DOM list itself before the shot.
  if ((page.viewportSize()?.width ?? 1280) >= 768) {
    await expect(page.locator('ul[aria-label="Workers of coordinator"]')).toBeVisible()
  }
  await shot(page, "sidebar-2783-task-open")
  await panel.getByRole("button", { name: "Close" }).click()
  await expect(panel).toHaveCount(0)
  await openMenu(page)
  // The phone's drawer is built when it opens, after the Task's panel is closed, so it starts folded.
  if ((page.viewportSize()?.width ?? 1280) >= 768) {
    await expect(bots(page).getByRole("list", { name: "Workers of coordinator" })).toBeVisible()
  }
  await expect(row).toBeVisible()
  await shot(page, "sidebar-2783-task-closed")

  await page.goto("/chats/cht_2")
  await openMenu(page)
  await expect(
    bots(page).getByRole("button", { name: /^Show the 5 workers of coordinator/ }),
  ).toHaveAttribute("aria-expanded", "false")
  await expect(bots(page).getByRole("list", { name: "Workers of coordinator" })).toHaveCount(0)
})

// Scenario (issue #2674): a busy Bot has more workers than the list shows at once. It shows five at work and the two
// newest done, "Show 4 more" adds the rest without hiding a row shown, and "Show fewer" goes back.
test("a busy Bot's workers show a few at a time", async ({ page }) => {
  const working = Array.from({ length: 8 }, (_, i) =>
    workTask(`tsk_w${i}`, i + 1, `Port module ${i + 1} to the new API`, "running"),
  )
  const finished = Array.from({ length: 3 }, (_, i) =>
    workTask(`tsk_d${i}`, 20 + i, `Delete old module ${i + 1}`, "succeeded"),
  )
  await fakeServer(page, chats, [held], {
    runs: [workRun],
    tasks: [...working, ...finished],
    questions: [],
  })
  await page.goto("/chats/cht_5")
  await openMenu(page)
  await bots(page)
    .getByRole("button", { name: /^Show the 11 workers of coordinator/ })
    .click()
  const list = bots(page).getByRole("list", { name: "Workers of coordinator" })
  await expect(list.getByRole("link")).toHaveCount(7)
  await expect(list.getByRole("link").nth(5)).toContainText("Delete old module 1")
  await showList(page)
  await shot(page, "sidebar-workers-more")

  await bots(page).getByRole("button", { name: "Show 4 more" }).click()
  await expect(list.getByRole("link")).toHaveCount(11)
  await expect(list).toContainText("Delete old module 1")
  await expect(list).toContainText("Delete old module 2")
  await shot(page, "sidebar-workers-all")

  await bots(page).getByRole("button", { name: "Show fewer" }).click()
  await expect(list.getByRole("link")).toHaveCount(7)
})
