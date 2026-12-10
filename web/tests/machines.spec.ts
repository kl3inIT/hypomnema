import { expect, test, type Page } from "@playwright/test"
import { shot } from "./shot.js"

// The Machines page, built, against a fake client API, on a phone and a desktop.

const GiB = 2 ** 30
const now = new Date().toISOString()

const node = (id: string, name: string, m: object = {}) => ({
  id,
  name,
  status: "active",
  named_only: false,
  max_dispatches: 4,
  reserved: { cpu_millis: 0, memory_bytes: 0 },
  allocatable: { cpu_millis: 0, memory_bytes: 0 },
  requested: { cpu_millis: 0, memory_bytes: 0 },
  runtimes: [
    { runtime: "claude", path: "/usr/bin/claude", version: "2.1.0" },
    { runtime: "codex", path: "/usr/bin/codex", version: "0.50.0" },
  ],
  system: {
    daemon_version: "0.4.0",
    os: "linux",
    arch: "amd64",
    cpus: 8,
    memory_bytes: 32 * GiB,
    disk_bytes: 200 * GiB,
  },
  stats: {
    cpu_percent: 23.4,
    memory_used_bytes: 12 * GiB,
    disk_used_bytes: 150 * GiB,
    load1: 1.2,
    at: now,
  },
  last_seen_at: now,
  connected: true,
  active: 3,
  created_at: now,
  ...m,
})

// fleet is the agent CLIs while their updates are off (issue #919), made-up versions as the vendors name them.
const fleet = (on: boolean) => ({
  on,
  clis: [
    {
      name: "claude",
      retry: 0,
      latest: "2.1.332",
      looked_at: now,
      ...(on && {
        target: "2.1.332",
        downloads: [
          { system: "linux/amd64", bytes: 402325736 },
          { system: "linux/arm64", bytes: 385475840 },
        ],
      }),
      ...(!on && { downloads: [] }),
      passed: [],
    },
    {
      name: "codex",
      retry: 0,
      latest: "0.172.0",
      looked_at: now,
      ...(on && { target: "0.172.0", downloads: [{ system: "linux/amd64", bytes: 200434347 }] }),
      ...(!on && { downloads: [] }),
      passed: ["0.172.0", "0.170.0"],
    },
    {
      name: "omp",
      retry: 0,
      latest: "19.3.0",
      looked_at: now,
      target: on ? "19.3.0" : "18.18.6",
      downloads: on ? [{ system: "linux/amd64", bytes: 309758128 }] : [],
      passed: ["18.18.6"],
    },
    {
      name: "opencode",
      retry: 0,
      latest: "2.4.3",
      looked_at: now,
      lookup_error: "https://registry.npmjs.org/@opencode/cli/latest answered 503",
      target: "2.2.7",
      downloads: on ? [{ system: "linux/amd64", bytes: 121205002 }] : [],
      passed: ["2.2.7"],
    },
  ],
})

async function fakeServer(
  page: Page,
  diskPressure = false,
  memoryLimits = false,
  clis = false,
  others = false,
  startsFailing = false,
  mac = false,
) {
  let nodes = [
    // This one runs agy beside Claude Code, as its workers can since issue #1956.
    node("nod_1", "aioffice-app", {
      runtimes: [
        { runtime: "claude", path: "/usr/bin/claude", version: "2.1.0" },
        { runtime: "agy", path: "/usr/bin/agy", version: "1.5.23" },
      ],
    }),
    node("nod_2", "gpu-box", {
      status: "drained",
      active: 0,
      stats: {
        cpu_percent: 71,
        memory_used_bytes: 30 * GiB,
        disk_used_bytes: 40 * GiB,
        load1: 6.1,
        at: now,
      },
    }),
    node("nod_3", "old-laptop", {
      connected: false,
      active: 0,
      last_seen_at: new Date(Date.now() - 2 * 86_400_000).toISOString(),
    }),
  ]
  if (diskPressure) {
    const disk = { floor_bytes: 5 * GiB, trim_bytes: 15 * GiB, at: now, age_ms: 4000 }
    const storage = (used: number) => ({
      system: { ...nodes[0].system, disk_bytes: 100 * GiB },
      stats: { ...nodes[0].stats, disk_used_bytes: used * GiB },
    })
    nodes = [
      node("nod_1", "build-node", { ...storage(100), disk: { ...disk, free_bytes: 0 } }),
      node("nod_2", "worker-node", { ...storage(92), disk: { ...disk, free_bytes: 8 * GiB } }),
      node("nod_3", "new-node", { ...storage(65), disk: { ...disk, age_ms: 31000 } }),
    ]
  }
  if (memoryLimits) {
    nodes = [
      node("nod_1", "aioffice-app", { memory_limit: { on: true } }),
      node("nod_2", "gpu-box", {
        memory_limit: {
          on: false,
          reason:
            "the systemd user manager does not delegate the memory controller (user@1003.service has: cpu pids)",
        },
      }),
      nodes[2],
    ]
  }
  if (clis) {
    nodes = [
      node("nod_1", "aioffice-app", {
        tools: [
          {
            name: "codex",
            version: "0.170.0",
            wanted: "0.172.0",
            error:
              "waiting for disk: codex 0.172.0 needs 765 MB above the disk floor of 5120 MB, and 5600 MB are free",
            tries: 1,
          },
        ],
      }),
      nodes[1],
      nodes[2],
    ]
  }
  if (others) {
    nodes = [
      node("nod_1", "aioffice-app", {
        stats: {
          cpu_percent: 68,
          memory_used_bytes: 20 * GiB,
          disk_used_bytes: 150 * GiB,
          load1: 5.4,
          others_cpu_percent: 52.4,
          others_memory_bytes: 9 * GiB,
          at: now,
        },
      }),
      node("nod_2", "gpu-box"),
      nodes[2],
    ]
  }
  if (startsFailing) {
    nodes = [
      node("nod_1", "aioffice-app", {
        active: 0,
        unavailable_at: new Date(Date.now() - 60_000).toISOString(),
        unavailable_reason: "start_failed",
      }),
      nodes[1],
      nodes[2],
    ]
  }
  if (mac) {
    nodes = [
      nodes[0],
      node("nod_2", "dat-macbook", {
        system: { ...nodes[0].system, os: "darwin", arch: "arm64" },
        memory_limit: {
          on: false,
          reason: "this system has no cgroups to limit the workers' memory",
        },
        temp_isolation: { on: false, reason: "bubblewrap is not available on macOS" },
      }),
      nodes[2],
    ]
  }
  let on = false
  const calls: string[] = []

  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (request.method() !== "GET") calls.push(call)

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /nodes":
        return json({ data: nodes })
      case "GET /agent-clis":
        return clis ? json(fleet(on)) : json({ code: "forbidden", message: "only the owner" }, 403)
      case "PUT /agent-clis":
        on = (request.postDataJSON() as { on: boolean }).on

        return json(fleet(on))
      case "POST /nodes": {
        const { name } = request.postDataJSON() as { name: string }
        const added = node("nod_4", name, {
          connected: false,
          active: 0,
          runtimes: [],
          system: undefined,
          stats: undefined,
          last_seen_at: undefined,
        })
        nodes = [...nodes, added]

        return json({ node: added, token: "hnt_shown_once" }, 201)
      }
      case "GET /nodes/nod_2/status-changes":
        // Issue #2557: who drained gpu-box and why, and the Bot's resume before it, approved by the owner.
        return json({
          data: [
            {
              id: 3,
              from: "active",
              status: "drained",
              actor_kind: "server",
              actor: "hypomnema nodes",
              reason: "hung at RAM 98.7 % beside the GPU models",
              created_at: new Date(Date.now() - 3 * 3_600_000).toISOString(),
            },
            {
              id: 2,
              from: "drained",
              status: "active",
              actor_kind: "bot",
              actor: "coordinator",
              actor_name: "bot coordinator in chat cht_1",
              reason: "the owner asked for more workers",
              created_at: new Date(Date.now() - 26 * 3_600_000).toISOString(),
            },
            {
              id: 1,
              from: "active",
              status: "drained",
              actor_kind: "user",
              actor: "usr_1",
              actor_name: "admin",
              reason: "",
              created_at: new Date(Date.now() - 50 * 3_600_000).toISOString(),
            },
          ],
        })
      case "POST /nodes/nod_2/resume":
        nodes = nodes.map((n) => (n.id === "nod_2" ? { ...n, status: "active" } : n))

        return json(nodes[1])
      case "POST /nodes/nod_1/resume": {
        const {
          unavailable_at: _at,
          unavailable_reason: _reason,
          ...resumed
        } = nodes[0] as Record<string, unknown>
        nodes = [resumed as (typeof nodes)[number], ...nodes.slice(1)]

        return json(nodes[0])
      }
      case "PATCH /nodes/nod_3": {
        const { named_only } = request.postDataJSON() as { named_only: boolean }
        nodes = nodes.map((n) => (n.id === "nod_3" ? { ...n, named_only } : n))

        return json(nodes[2])
      }
      case "DELETE /nodes/nod_1":
        return json({ code: "conflict", message: "the node still runs 3 Dispatches" }, 409)
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "GET /chats":
      case "GET /questions":
      case "GET /profiles":
        return json({ data: [] })
      default:
        return json({ code: "not_found", message: "not found" }, 404)
    }
  })

  return calls
}

for (const theme of ["light", "dark"] as const) {
  test(`disk pressure stays separate from connectivity in ${theme} mode`, async ({ page }) => {
    await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    await fakeServer(page, true)
    await page.goto("/settings/machines")
    await expect(page.locator("html")).toHaveClass(new RegExp(theme))
    const blocked = page.getByRole("article", { name: "build-node" })
    await expect(blocked).toContainText("Online")
    await expect(blocked).toContainText("0.0 GiB free · Takes no new work")
    await expect(blocked).toContainText("Floor 5.0 GiB · Trim 15.0 GiB · 4s ago")
    await expect(blocked.getByRole("meter", { name: "Disk" })).toHaveAttribute("data-tone", "crit")
    const warning = page.getByRole("article", { name: "worker-node" })
    await expect(warning).toContainText("8.0 GiB free · Low disk")
    await expect(warning.getByRole("meter", { name: "Disk" })).toHaveAttribute("data-tone", "warn")
    const stale = page.getByRole("article", { name: "new-node" })
    await expect(stale).toContainText("Not measured")
    await expect(stale.getByRole("meter", { name: "Disk" })).toHaveAttribute("data-tone", "off")
    await shot(page, `machines-disk-${theme}`)
  })
}

// Scenario: one machine runs its workers under a memory ceiling, one cannot and says why, and one of an earlier
// release says nothing (issue #1313). Only the second says its memory is not limited, on a phone and a desktop.
for (const theme of ["light", "dark"] as const) {
  test(`a machine whose workers' memory is not limited says why in ${theme} mode`, async ({
    page,
  }) => {
    await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    await fakeServer(page, false, true)
    await page.goto("/settings/machines")
    await expect(page.locator("html")).toHaveClass(new RegExp(theme))
    await expect(page.getByRole("article", { name: "gpu-box" })).toContainText(
      "Memory not limited: the systemd user manager does not delegate the memory controller",
    )
    await expect(page.getByRole("article", { name: "aioffice-app" })).not.toContainText(
      "Memory not limited",
    )
    await expect(page.getByRole("article", { name: "old-laptop" })).not.toContainText(
      "Memory not limited",
    )
    await shot(page, `machines-memory-${theme}`)
  })
}

// Scenario: a machine that measures its workers says what its other processes use under its CPU and memory, the
// share of a CI runner or a local model that keeps new work away from it (issue #2287); one that does not measure
// its workers says nothing of them.
for (const theme of ["light", "dark"] as const) {
  test(`a machine says what its other processes use in ${theme} mode`, async ({ page }) => {
    await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    await fakeServer(page, false, false, false, true)
    await page.goto("/settings/machines")
    await expect(page.locator("html")).toHaveClass(new RegExp(theme))
    const shared = page.getByRole("article", { name: "aioffice-app" })
    await expect(shared).toContainText("Others 52%")
    await expect(shared).toContainText("Others 9.0 GiB")
    await expect(page.getByRole("article", { name: "gpu-box" })).not.toContainText("Others")
    await shot(page, `machines-others-${theme}`)
  })
}

// Scenario: the owner reads the agent CLIs every machine keeps while their updates are off, and a machine that keeps
// Codex 0.170.0 because its disk is low says so on its card (issue #919). Turning the updates on asks first, naming
// the versions every machine will install.
for (const theme of ["light", "dark"] as const) {
  test(`the agent CLIs' updates are off until the owner says yes in ${theme} mode`, async ({
    page,
  }) => {
    await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    const calls = await fakeServer(page, false, false, true)
    await page.goto("/settings/machines")
    await expect(page.locator("html")).toHaveClass(new RegExp(theme))
    const app = page.getByRole("article", { name: "aioffice-app" })
    await expect(app).toContainText("Codex 0.172.0 not used: waiting for disk")
    await expect(page.getByRole("article", { name: "gpu-box" })).not.toContainText("not used")
    await shot(page, `machines-cli-update-failed-${theme}`)

    const section = page.getByRole("region", { name: "Agent CLIs" })
    await section.scrollIntoViewIfNeeded()
    await expect(section).toContainText("Off: machines keep what this release pins")
    await expect(section.getByRole("listitem", { name: "Claude Code" })).toContainText(
      "Each machine's own",
    )
    await expect(section.getByRole("listitem", { name: "omp" })).toContainText("18.18.6")
    await shot(page, `machines-clis-off-${theme}`)

    await section.getByRole("switch", { name: "Update automatically" }).click()
    const dialog = page.getByRole("alertdialog")
    await expect(dialog).toContainText("Update the agent CLIs on every machine?")
    await expect(dialog).toContainText("Codex0.172.0")
    await shot(page, `machines-clis-ask-${theme}`)
    expect(calls).toEqual([])

    await dialog.getByRole("button", { name: "Update every machine" }).click()
    await expect(section.getByRole("switch", { name: "Update automatically" })).toBeChecked()
    await expect(section.getByRole("listitem", { name: "Claude Code" })).toContainText("2.1.332")
    expect(calls).toEqual(["PUT /agent-clis"])
    await section.scrollIntoViewIfNeeded()
    await shot(page, `machines-clis-on-${theme}`)
  })
}

// Scenario: issue #2261. Workers failed to start on aioffice-app for Tasks that then started on another machine, so
// it was marked: it says "Starts failing" with a red dot, and the owner resumes it from its menu.
for (const theme of ["light", "dark"] as const) {
  test(`a machine whose starts fail says so and is resumed in ${theme} mode`, async ({ page }) => {
    await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
    const calls = await fakeServer(page, false, false, false, false, true)
    await page.goto("/settings/machines")
    await expect(page.locator("html")).toHaveClass(new RegExp(theme))
    const app = page.getByRole("article", { name: "aioffice-app" })
    await expect(app).toContainText("Starts failing")
    await expect(page.getByRole("article", { name: "gpu-box" })).toContainText("Drained")
    await shot(page, `machines-starts-failing-${theme}`)

    await page.getByRole("button", { name: "Actions for aioffice-app" }).click()
    await page.getByRole("menuitem", { name: "Resume" }).click()
    await expect(app).toContainText("Online")
    expect(calls).toEqual(["POST /nodes/nod_1/resume"])
    await shot(page, `machines-starts-failing-resumed-${theme}`)
  })
}

// Scenario: the owner looks at the machines as cards, shows only the offline ones from the View menu's Status
// group, then looks at them as a table that scrolls inside its box, and the choice survives a reload.
test("the machines show as cards and as a table", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/machines")

  await expect(page.getByRole("heading", { name: "Machines", level: 1 })).toBeVisible()
  await expect(page.getByText("The machines your workers run on.")).toBeVisible()
  const app = page.getByRole("article", { name: "aioffice-app" })
  await expect(app).toContainText("Online")
  await expect(app).toContainText("3 of 4")
  await expect(app.getByRole("meter", { name: "Disk" })).toHaveAttribute("data-tone", "warn")
  // agy shows under Antigravity's mark, its image loaded (issue #1956).
  const agy = app.getByTitle("Antigravity CLI").first().locator("img")
  await expect(agy).toBeAttached()
  await expect(agy).toHaveJSProperty("complete", true)
  await expect(agy).not.toHaveJSProperty("naturalWidth", 0)
  await expect(page.getByRole("article", { name: "old-laptop" })).toContainText(
    "Offline · seen 2d ago",
  )
  await shot(page, "machines-grid")

  // The counts are the View menu's Status group, which filters the cards, as Beszel's.
  await page.getByRole("button", { name: "View" }).click()
  await expect(page.getByRole("menuitemradio", { name: "Drained (1)" })).toBeVisible()
  await page.getByRole("menuitemradio", { name: "Offline (1)" }).click()
  await expect(page.getByRole("menuitemradio", { name: "Offline (1)" })).toBeChecked()
  // The grid has no columns to choose.
  await expect(page.getByRole("menuitemcheckbox")).toHaveCount(0)
  await shot(page, "machines-grid-view-status")
  await page.keyboard.press("Escape")
  await expect(page.getByRole("article")).toHaveCount(1)
  await expect(page.getByRole("article", { name: "old-laptop" })).toBeVisible()
  await page.getByRole("button", { name: "View" }).click()
  await page.getByRole("menuitemradio", { name: "All machines" }).click()
  await page.keyboard.press("Escape")
  await expect(page.getByRole("article")).toHaveCount(3)

  await page.getByRole("button", { name: "table" }).click()
  await expect(page.getByRole("row", { name: /gpu-box/ })).toContainText("Drained")
  await shot(page, "machines-table")
  // The page itself does not scroll sideways: the table does, inside its box.
  expect(await page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")).toBe(
    true,
  )
  // On a laptop the table fits without scrolling: its low-value columns start hidden (issue #242).
  const table = page.getByRole("table")
  if (test.info().project.name === "desktop") {
    expect(
      await table.evaluate((t) => t.parentElement!.scrollWidth <= t.parentElement!.clientWidth),
    ).toBe(true)
  }
  await expect(page.getByRole("columnheader", { name: "Load Avg" })).toHaveCount(0)

  // The View menu shows a hidden column, as Beszel's; the menu stays open for the next one.
  await page.getByRole("button", { name: "View" }).click()
  await page.getByRole("menuitemcheckbox", { name: "Agent" }).click()
  await expect(page.getByRole("menuitemcheckbox", { name: "Agent" })).toBeChecked()
  await shot(page, "machines-table-view")
  await page.keyboard.press("Escape")
  await expect(page.getByRole("columnheader", { name: "Agent" })).toBeVisible()

  await page.reload()
  await expect(page.getByRole("table")).toBeVisible()
  // The columns chosen are kept too.
  await expect(page.getByRole("columnheader", { name: "Agent" })).toBeVisible()
})

// Scenario: each card's CPU, Memory and Disk meters fill the card's value column, so their tracks are as wide as each
// other's, whatever the lines under them say (issue #2511), and the table keeps its columns.
test("the meters of a card are as wide as each other", async ({ page }) => {
  await fakeServer(page, false, false, false, false, false, true)
  await page.goto("/settings/machines")
  for (const name of ["aioffice-app", "dat-macbook"]) {
    const card = page.getByRole("article", { name })
    const widths = await Promise.all(
      ["CPU", "Memory", "Disk"].map(async (label) => {
        const box = await card.getByRole("meter", { name: label }).boundingBox()
        return box!.width
      }),
    )
    expect(Math.abs(widths[0] - widths[1])).toBeLessThanOrEqual(1)
    expect(Math.abs(widths[0] - widths[2])).toBeLessThanOrEqual(1)
    // A bar beside only its number was about 60px wide.
    expect(widths[0]).toBeGreaterThan(80)
  }
  await expect(page.getByRole("article", { name: "dat-macbook" })).toContainText(
    "Temp isolation off",
  )
  await shot(page, "machines-mac-grid")
  await page.getByRole("button", { name: "table" }).click()
  await expect(page.getByRole("row", { name: /dat-macbook/ })).toBeVisible()
  await shot(page, "machines-mac-table")
})

// Scenario: the owner adds a machine and gets its token and install line once; then resumes a drained machine,
// and is refused when removing one that still works.
test("the owner adds, resumes and fails to remove a machine", async ({ page, baseURL }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/machines")

  await page.getByRole("button", { name: "Add machine" }).click()
  const dialog = page.getByRole("dialog")
  await dialog.getByLabel("Name").fill("new-box")
  await shot(page, "machines-add")
  await dialog.getByRole("button", { name: "Add" }).click()
  await expect(dialog.getByLabel("Token", { exact: true })).toHaveText("hnt_shown_once")
  await expect(dialog.getByLabel("Install line", { exact: true })).toHaveText(
    `curl -fsSL ${new URL("/install/node.sh", baseURL)} | sh`,
  )
  await dialog.getByRole("button", { name: "Done" }).click()
  await expect(page.getByText("hnt_shown_once")).toHaveCount(0)
  await expect(page.getByRole("article", { name: "new-box" })).toContainText("Offline · never seen")

  await page.getByRole("button", { name: "Actions for gpu-box" }).click()
  await page.getByRole("menuitem", { name: "Resume" }).click()
  await expect(page.getByRole("article", { name: "gpu-box" })).toContainText("Online")
  // Wait for gpu-box's closing menu to unmount before opening aioffice-app's menu,
  // otherwise both menus match getByRole("menuitem", { name: "Remove" }) (#2275).
  await expect(page.getByRole("menu")).toHaveCount(0)

  await page.getByRole("button", { name: "Actions for aioffice-app" }).click()
  await page.getByRole("menuitem", { name: "Remove" }).click()
  const confirm = page.getByRole("alertdialog")
  await confirm.getByRole("button", { name: "Remove" }).click()
  await expect(confirm.getByRole("alert")).toHaveText("the node still runs 3 Dispatches")

  expect(calls).toEqual(["POST /nodes", "POST /nodes/nod_2/resume", "DELETE /nodes/nod_1"])
})

// Scenario (issue #2557): the owner reads who drained gpu-box and why, from its menu: each change, newest first,
// names who made it (the server's command, a Bot, a user signed in to the web) and the reason, or says none was given.
test("the owner reads who changed a machine's status", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/settings/machines")

  await page.getByRole("button", { name: "Actions for gpu-box" }).click()
  await page.getByRole("menuitem", { name: "Status history" }).click()

  const dialog = page.getByRole("dialog", { name: "Status history of gpu-box" })
  const changes = dialog
    .getByRole("list", { name: "Status history of gpu-box" })
    .getByRole("listitem")
  await expect(changes).toHaveCount(3)
  await expect(changes.nth(0)).toContainText("Drained by hypomnema nodes (server command)")
  await expect(changes.nth(0)).toContainText("hung at RAM 98.7 % beside the GPU models")
  await expect(changes.nth(1)).toContainText("Resumed by bot coordinator in chat cht_1 (Bot)")
  await expect(changes.nth(1)).toContainText("the owner asked for more workers")
  await expect(changes.nth(2)).toContainText("Drained by admin (signed in to the web)")
  await expect(changes.nth(2)).toContainText("No reason given.")
  await shot(page, "machines-status-history")

  await dialog.getByRole("button", { name: "Close" }).click()
  await expect(dialog).toHaveCount(0)
})

// Scenario: the owner's laptop is made to take only the work that names it (issue #2297), from its menu: its card says
// so, and the menu turns it back to taking any work.
test("the owner makes a machine take only the work that names it", async ({ page }) => {
  const calls = await fakeServer(page)
  await page.goto("/settings/machines")
  const laptop = page.getByRole("article", { name: "old-laptop" })
  await expect(laptop).not.toContainText("Named work only")

  await page.getByRole("button", { name: "Actions for old-laptop" }).click()
  await shot(page, "machines-named-only-menu")
  await page.getByRole("menuitem", { name: "Take only work that names it" }).click()
  await expect(laptop).toContainText("Named work only")
  await expect(laptop).toContainText("Offline · seen 2d ago")
  // The note does not squeeze the machine's name out of its card.
  const name = laptop.getByRole("heading", { name: "old-laptop" }).getByText("old-laptop")
  expect(await name.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true)
  await shot(page, "machines-named-only")

  await page.getByRole("button", { name: "table" }).click()
  await expect(page.getByRole("row", { name: /old-laptop/ })).toContainText("Named work only")
  await shot(page, "machines-named-only-table")
  // The first menu, closing, would match the second's items until it unmounts (#2275).
  await expect(page.getByRole("menu")).toHaveCount(0)

  await page.getByRole("button", { name: "Actions for old-laptop" }).click()
  await page.getByRole("menuitem", { name: "Take any work" }).click()
  await expect(page.getByRole("row", { name: /old-laptop/ })).not.toContainText("Named work only")

  expect(calls).toEqual(["PATCH /nodes/nod_3", "PATCH /nodes/nod_3"])
})

// Scenario: the Machines are in Settings, under Workers beside the Agents (issue #857): a computer shows Settings'
// sidebar with Machines picked, a phone a way back to the list of Settings' sections.
test("the Machines open in Settings under Workers", async ({ page, isMobile }) => {
  await fakeServer(page)
  await page.goto("/settings/machines")

  await expect(page.getByRole("heading", { name: "Machines", level: 1 })).toBeVisible()
  await expect(page.getByRole("navigation", { name: "Places" })).toHaveCount(0)
  if (isMobile) {
    await shot(page, "settings-machines")
    await page.getByRole("link", { name: "Settings" }).click()
    await expect(page).toHaveURL(/\/settings$/)
    const workers = page.getByRole("region", { name: "Workers" })
    await expect(workers.getByRole("link")).toHaveText([
      "Skills",
      "Repositories",
      "Worker profiles",
      "Machines",
    ])
    await workers.scrollIntoViewIfNeeded()
    await shot(page, "settings-workers")
    await workers.getByRole("link", { name: "Worker profiles" }).click()
    await expect(page).toHaveURL(/\/settings\/agents$/)

    return
  }

  const workers = page
    .getByRole("navigation", { name: "Settings" })
    .locator("div")
    .filter({ has: page.getByText("Workers", { exact: true }) })
  await expect(workers.getByRole("link")).toHaveText([
    "Skills",
    "Repositories",
    "Worker profiles",
    "Machines",
  ])
  await expect(workers.getByRole("link", { name: "Machines" })).toHaveClass(/active/)
  await workers.scrollIntoViewIfNeeded()
  await shot(page, "settings-machines")
})
