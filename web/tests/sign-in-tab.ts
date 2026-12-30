import { expect, type Page, type WebSocketRoute } from "@playwright/test"

import type { Muse } from "../src/api/generated/types.gen.js"

// What the sign-in dialogs' tests share (issue #1536): a fake client API and a fake view WebSocket for the owner's
// tab of the shared browser. The tab is a local test page with made-up words, two buttons, two fields and a tall
// layout, drawn by this browser at the size the view asks for, as the control plane gives it: the box's own size for
// a sign-in, at least a desktop wide otherwise (fill.go). No real site is opened and no real account is used.
// UI_THEME picks the pictures' theme.

const testPage = `<!doctype html><html><head><meta name="viewport" content="width=device-width">
<style>
  body { margin: 0; font: 16px system-ui, sans-serif; color: #111; background: #f4f4f5 }
  header { height: 56px; background: #18181b; color: #fff; display: flex; align-items: center; padding: 0 16px; font-weight: 600 }
  main { max-width: 400px; margin: 32px auto; padding: 24px; background: #fff; border-radius: 12px; border: 1px solid #e4e4e7 }
  h1 { font-size: 24px; margin: 0 0 16px }
  input, button { display: block; box-sizing: border-box; width: 100%; margin: 12px 0; padding: 12px; font-size: 16px; border-radius: 8px }
  input { border: 1px solid #a1a1aa }
  button { border: 0; background: #e4e4e7 }
  button.primary { background: #18181b; color: #fff }
  .tall { height: 1200px; margin: 24px; border: 2px dashed #a1a1aa; border-radius: 12px; padding: 12px; color: #52525b }
</style></head><body>
<header>Example sign-in (a local test page)</header>
<main><h1>Log in to Example</h1>
<input placeholder="Email or username (made-up)"><input type="password" placeholder="Password">
<button class="primary">Continue with email</button><button>Continue with phone</button></main>
<div class="tall">More of the page, reached by scrolling</div></body></html>`

// fill is the control plane's fillPage: the pane's shape at least a desktop wide, at most twice as tall as wide.
function fill(width: number, height: number) {
  const w = Math.max(Math.round(width), 1280)

  return { width: w, height: Math.min(Math.round((height * w) / width), 2 * w, 3840) }
}

type Size = { width: number; height: number }

type Answer = { status?: 204; body?: unknown }

// fakeServer answers the API of the Muse page, and whatever `answer` adds for another sign-in's page, and plays the owner's tab on the view's WebSocket. As the control plane, it
// holds the tab for the owner from takeControl until releaseControl, whichever view asked, and answers a resize with
// the tab's new size and a frame of the test page at that size. `refuse` answers the first takeControl with the
// agent's control, as a take that was not given.
export async function fakeServer(
  page: Page,
  options: { refuse?: boolean; answer?: (call: string) => Answer | undefined } = {},
) {
  const tickets: string[] = []
  const sockets: WebSocketRoute[] = []
  const sent: Record<string, unknown>[] = []
  let held = false
  let refuse = options.refuse ?? false
  let museChecks = 0
  const frames = new Map<string, Buffer>()

  const draw = async (size: Size) => {
    const key = `${size.width}x${size.height}`
    let jpeg = frames.get(key)
    if (!jpeg) {
      // The control plane's frames are in CSS pixels (film.go), whatever the device's pixel ratio.
      const tab = await page
        .context()
        .browser()!
        .newPage({ viewport: size, deviceScaleFactor: 1, isMobile: false })
      await tab.setContent(testPage)
      jpeg = await tab.screenshot({ type: "jpeg", quality: 85 })
      await tab.close()
      frames.set(key, jpeg)
    }

    return jpeg
  }

  const muse: Muse = { accounts: [], tools_on: true }

  const theme = process.env.UI_THEME
  if (theme) await page.addInitScript((choice) => localStorage.setItem("theme", choice), theme)
  await page.addInitScript({ content: "localStorage.setItem('hypomnema.token', 'secret')" })
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    const added = options.answer?.(call)
    if (added) return added.status === 204 ? route.fulfill({ status: 204 }) : json(added.body)
    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "POST /gateway/muse/sign-in":
        return route.fulfill({ status: 204 })
      case "GET /gateway/muse":
        return json(muse)
      case "POST /gateway/muse/sign-in/check": {
        museChecks++
        if (museChecks < 3)
          return json({
            done: false,
            waiting: "Sign in to Muse in the browser; waiting for its session.",
          })
        const added = {
          id: "acc_1",
          label: "growth",
          position: 1,
          on: true,
          state: "signed_in" as const,
          resting: false,
          usage: "unknown" as const,
        }
        muse.accounts = [added]

        return json({ done: true, account: added })
      }
      case "POST /browser/tabs/owner/views":
        tickets.push(`ticket-${tickets.length + 1}`)

        return json({ ticket: tickets.at(-1), expires_at: new Date().toISOString() }, 201)
      case "GET /browser":
        return json({ installed: true, running: true, held, tabs: [] })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      default:
        return json({ data: [] })
    }
  })

  const say = (ws: WebSocketRoute, message: object | Buffer) => {
    try {
      ws.send(Buffer.isBuffer(message) ? message : JSON.stringify(message))
    } catch {
      // The view closed meanwhile.
    }
  }
  const control = (ws: WebSocketRoute) =>
    say(ws, { type: "control", controller: held ? "you" : "agent" })

  await page.routeWebSocket(/\/api\/v1\/browser\/views\//, (ws) => {
    sockets.push(ws)
    let latestResize = 0
    ws.onMessage(async (message) => {
      const input = JSON.parse(String(message)) as Record<string, unknown>
      sent.push(input)
      if (input.type === "takeControl") {
        if (refuse) refuse = false
        else held = true
        sockets.forEach(control)
      }
      if (input.type === "releaseControl") {
        held = false
        sockets.forEach(control)
      }
      if (input.type === "resize") {
        const seq = ++latestResize
        const asked = { width: Number(input.width), height: Number(input.height) }
        const size = input.own
          ? { width: Math.round(asked.width), height: Math.round(asked.height) }
          : fill(asked.width, asked.height)
        const jpeg = await draw(size)
        // A newer resize may arrive while draw() renders an uncached size; drop the superseded frame so it cannot
        // overwrite the newer canvas size (issue #1952).
        if (seq !== latestResize) return
        say(ws, { type: "viewport", ...size })
        say(ws, jpeg)
      }
    })
    control(ws)
    say(ws, { type: "url", url: "https://signin.example/login" })
  })

  return {
    tickets,
    sent,
    of: (type: string) => sent.filter((m) => m.type === type),
    checks: () => ({ muse: museChecks }),
    // lose ends the owner's hold, as five minutes without input do.
    lose: () => {
      held = false
      sockets.forEach(control)
    },
    // drop closes the view's WebSocket as a network that went away does; the view connects again.
    drop: () => sockets.at(-1)!.close({ code: 1011, reason: "gone away" }),
  }
}

export const picture = (page: Page) => page.getByRole("dialog").locator("canvas")
export const painted = (page: Page) =>
  expect
    .poll(() => page.evaluate<number>("document.querySelector('[role=dialog] canvas')?.width ?? 0"))
    .toBeGreaterThan(0)
export const focused = (page: Page) =>
  page.evaluate<string | null>("document.activeElement?.getAttribute('aria-label') ?? null")
export const controlNote = (page: Page) =>
  page.getByRole("dialog").getByRole("region", { name: "Control of your tab" })
export const pasteHint = /(Ctrl\+V|⌘V) pastes/
// fillsItsBox says the view reaches the bottom of the box it is in.
export const fillsItsBox = (page: Page) =>
  page.evaluate<boolean>(`(() => {
    const view = document.querySelector("[role=dialog] [data-testid=browser-view]")
    const shown = view.getBoundingClientRect()
    const box = view.parentElement.getBoundingClientRect()
    return Math.abs(shown.bottom - box.bottom) <= 2 && shown.height > 0
  })()`)

// the box the tab is drawn in: the canvas's parent.
const box = async (page: Page) => {
  const rect = (await picture(page).locator("..").boundingBox())!

  return { width: Math.round(rect.width), height: Math.round(rect.height) }
}

// settled waits until the view's last resize asked for the box's own size, as the dialog's layout settles, and
// returns that size.
export async function settled(
  page: Page,
  server: { of: (type: string) => Record<string, unknown>[] },
) {
  // The dialog grows to the window in a transition of its own.
  await page.waitForFunction(
    `document.getAnimations().every((a) => a.playState !== "running" || a.effect?.getTiming().iterations === Infinity)`,
  )
  // The box's resize, the server's new frame at that size and its painting follow one another over the socket; a
  // loaded CI runner took more than the default 5 s for them at the Muse dialog (run 47292000244, shard 4/8).
  await expect
    .poll(
      async () => {
        const last = server.of("resize").at(-1)
        const now = await box(page)

        const drawn = await page.evaluate<number[]>(
          "(() => { const c = document.querySelector('[role=dialog] canvas'); return [c.width, c.height] })()",
        )

        return (
          last?.own === true &&
          last.width === now.width &&
          last.height === now.height &&
          drawn[0] === now.width &&
          drawn[1] === now.height
        )
      },
      { timeout: 15_000 },
    )
    .toBe(true)

  return box(page)
}
