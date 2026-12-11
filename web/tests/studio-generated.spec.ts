import { readFileSync } from "node:fs"
import { fileURLToPath } from "node:url"

import { expect, test, type Page, type Route } from "@playwright/test"

import { shot } from "./shot.js"

// The Studio's kind "generated" (issue #2474, row 7), built, against a fake client API seeded with generated videos
// in each state, on a phone and a desktop: the library lists them beside a take, the kind Generated keeps them, a
// video made plays from its MP4, one still at the provider says it is queued or being generated, one that failed says
// why, and a library with none says how one is made. No provider is asked: the MP4 is a real H.264 clip the node's
// writer made (fixtures/take, as takes.spec.ts plays).

const clip = readFileSync(fileURLToPath(new URL("./fixtures/take/seg-001.mp4", import.meta.url)))
const frame = readFileSync(fileURLToPath(new URL("../public/icon-192x192.png", import.meta.url)))

const at = (minutes: number) => new Date(Date.UTC(2026, 11, 9, 9, minutes)).toISOString()

type Generation = {
  id: string
  state: "queued" | "running" | "succeeded" | "failed"
  prompt: string
  by: string
  minute: number
  seconds?: number
  error?: string
}

const generations: Generation[] = [
  {
    id: "vgen_made",
    state: "succeeded",
    prompt: "Một chú mèo lướt sóng lúc hoàng hôn, máy quay theo sát",
    by: "Atlas",
    minute: 50,
    seconds: 5,
  },
  {
    id: "vgen_running",
    state: "running",
    prompt: "A drone shot over Hạ Long Bay at dawn",
    by: "owner",
    minute: 55,
  },
  { id: "vgen_queued", state: "queued", prompt: "A red kite over a field", by: "Nova", minute: 58 },
  {
    id: "vgen_failed",
    state: "failed",
    prompt: "A crowd at a concert",
    by: "Atlas",
    minute: 40,
    error: "OutputVideoSensitiveContentDetected: the video may contain sensitive content",
  },
]

const model = "ep-20261026142005-2gr72"

const item = (g: Generation) => ({
  kind: "generated",
  id: g.id,
  title: g.prompt,
  bot: g.by,
  created_at: at(g.minute),
  length_ms: (g.seconds ?? 0) * 1000,
  state: g.state,
  model,
  ...(g.state === "succeeded"
    ? { thumbnail: `/api/v1/video/generations/${g.id}/thumbnail.jpg` }
    : {}),
  ...(g.error ? { error: g.error } : {}),
})

const take = {
  kind: "take",
  id: "tk_0123456789abcdef",
  source: "phone",
  title: "Đăng nhập cửa hàng",
  bot: "Atlas",
  created_at: at(45),
  length_ms: 13_000,
  state: "available",
  thumbnail: "/api/v1/takes/tk_0123456789abcdef/thumbnail.jpg",
}

const generation = (g: Generation) => ({
  id: g.id,
  state: g.state,
  provider: "seedance",
  model,
  prompt: g.prompt,
  duration: 5,
  resolution: "720p",
  ratio: "16:9",
  audio: true,
  mode: "text",
  draft: false,
  inputs: [],
  task_id: `cgt-${g.id}`,
  requested_by: g.by,
  poll_failures: 0,
  expires_at: at(g.minute + 48 * 60),
  completion_tokens: g.state === "succeeded" ? 108_900 : 0,
  file_bytes: g.state === "succeeded" ? clip.length : 0,
  thumbnail: g.state === "succeeded",
  created_at: at(g.minute),
  updated_at: at(g.minute + 3),
  ...(g.state === "succeeded"
    ? {
        video_seconds: 5,
        video_resolution: "720p",
        video_ratio: "16:9",
        finished_at: at(g.minute + 3),
      }
    : {}),
  ...(g.state === "failed" ? { finished_at: at(g.minute + 1) } : {}),
  ...(g.error ? { error: g.error } : {}),
})

// fakeServer answers the Studio's reads from the seeded rows, filtered by kind and state group as the server does.
async function fakeServer(page: Page, rows: Generation[]) {
  const asked: string[] = []

  await page.addInitScript({ content: "localStorage.setItem('hypomnema.token', 'secret')" })
  await page.route("**/api/v1/**", async (route: Route) => {
    const request = route.request()
    const url = new URL(request.url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (path.endsWith("/thumbnail.jpg")) {
      return route.fulfill({ status: 200, contentType: "image/png", body: frame })
    }
    const file = /^\/video\/generations\/([^/]+)\/video\.mp4$/.exec(path)
    if (file) {
      return route.fulfill({
        status: 200,
        headers: { "content-type": "video/mp4", "accept-ranges": "bytes" },
        body: clip,
      })
    }
    const one = /^\/video\/generations\/([^/]+)$/.exec(path)
    if (one) {
      const g = rows.find((r) => r.id === one[1])

      return g
        ? json(generation(g))
        : json({ code: "not_found", message: `no such generated video: ${one[1]}` }, 404)
    }
    if (path === "/studio/items") {
      asked.push(url.search)
      const kind = url.searchParams.get("kind")
      const state = url.searchParams.get("state")
      const group = (g: Generation) =>
        g.state === "failed" ? "failed" : g.state === "succeeded" ? "" : "in_progress"
      const data = [
        ...rows.filter((g) => !state || group(g) === state).map(item),
        ...(state ? [] : [take]),
      ]
        .filter((i) => !kind || i.kind === kind)
        .sort((a, b) => b.created_at.localeCompare(a.created_at) || a.id.localeCompare(b.id))

      return json({ data })
    }

    switch (path) {
      case "/me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "/browser":
        return json({ code: "unavailable", message: "this control plane has no browser" }, 503)
      case "/events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      case "/tasks":
        return json({ data: [], runs: [], after: 0 })
      case "/bots":
        return json({ data: [{ id: "coordinator", name: "Atlas", main: true }] })
      default:
        return json({ data: [] })
    }
  })

  return asked
}

// Media is what the test reads and drives of the player, its element's type not being in the tests' libraries.
type Media = { muted: boolean; currentTime: number; play: () => Promise<void>; pause: () => void }

const cards = (page: Page) => page.getByTestId("studio-item")

async function chooseKind(page: Page, name: string) {
  await page
    .getByRole("radio", { name })
    .or(page.getByRole("button", { name, exact: true }))
    .click()
}

// Scenario: the owner opens the Studio, where a Bot's generated videos are listed beside a take: the one made with
// its first frame, model and length, the ones queued and running turning, the one failed with its reason. The kind
// Generated keeps them; the one made opens its page and plays.
test("the Studio lists the generated videos and plays one", async ({ page }) => {
  const asked = await fakeServer(page, generations)
  await page.goto("/studio")

  await expect(cards(page)).toHaveCount(5)
  const made = page.getByRole("article", { name: generations[0]!.prompt })
  await expect(made).toContainText("Generated")
  await expect(made).toContainText("Ready")
  await expect(made).toContainText("0:05")
  await expect(made).toContainText(model)
  // The Bot and date line is not cut short by the model's long name.
  const footer = made.locator("p", { hasText: generations[0]!.by })
  expect(await footer.evaluate((p) => p.scrollWidth <= p.clientWidth)).toBe(true)
  await expect(made.locator("img")).toHaveAttribute(
    "src",
    "/api/v1/video/generations/vgen_made/thumbnail.jpg",
  )
  await expect(
    page.getByRole("article", { name: "A drone shot over Hạ Long Bay at dawn" }),
  ).toContainText("Generating")
  await expect(page.getByRole("article", { name: "A red kite over a field" })).toContainText(
    "Queued",
  )
  await expect(page.getByRole("article", { name: "A crowd at a concert" })).toContainText(
    "Moderation refused the video",
  )

  await chooseKind(page, "Generated")
  await expect(cards(page)).toHaveCount(4)
  expect(asked.at(-1)).toContain("kind=generated")
  await shot(page, "generated-list")

  await page.getByRole("link", { name: generations[0]!.prompt }).click()
  await expect(page).toHaveURL(/\/studio\/generated\/vgen_made$/)
  const player = page.getByTestId("generated-player")
  await expect(player).toHaveAttribute("src", "/api/v1/video/generations/vgen_made/video.mp4")
  await player.evaluate((v) => {
    const media = v as unknown as Media
    media.muted = true

    return media.play()
  })
  await expect
    .poll(() => player.evaluate((v) => (v as unknown as Media).currentTime))
    .toBeGreaterThan(0)
  await player.evaluate((v) => (v as unknown as Media).pause())
  await expect(page.getByRole("complementary", { name: "Details" })).toContainText(model)
  await shot(page, "generated-playing")
})

// rangedClip answers the MP4 as the control plane does (http.ServeContent): a Range with its bytes and 206, and keeps
// the Range each request asked.
async function rangedClip(page: Page) {
  const ranges: string[] = []

  await page.route("**/api/v1/video/generations/*/video.mp4", async (route) => {
    const range = route.request().headers()["range"] ?? ""
    ranges.push(range)
    const asked = /^bytes=(\d+)-(\d*)$/.exec(range)
    if (!asked) return route.fulfill({ status: 200, contentType: "video/mp4", body: clip })
    const start = Number(asked[1])
    const end = asked[2] ? Number(asked[2]) : clip.length - 1

    return route
      .fulfill({
        status: 206,
        headers: {
          "content-type": "video/mp4",
          "accept-ranges": "bytes",
          "content-range": `bytes ${start}-${end}/${clip.length}`,
        },
        body: clip.subarray(start, end + 1),
      })
      .catch(() => undefined)
  })

  return ranges
}

// Scenario: the owner plays a generated video on Kibo UI's player (issue #2531) from the keyboard: k plays and pauses,
// the right arrow seeks forward. The video element is still the browser's, so it reads the MP4 by ranges from the
// control plane, as the native player did. The poster shows before it plays, and the download stays in the bar.
test("the player plays and seeks from the keyboard, reading the MP4 by ranges", async ({
  page,
}) => {
  await fakeServer(page, generations)
  const ranges = await rangedClip(page)
  await page.goto("/studio/generated/vgen_made")

  const player = page.getByTestId("generated-player")
  await expect(player).toHaveAttribute(
    "poster",
    "/api/v1/video/generations/vgen_made/thumbnail.jpg",
  )
  await expect(page.getByRole("button", { name: "Download the video" })).toHaveAttribute(
    "href",
    "/api/v1/video/generations/vgen_made/video.mp4",
  )
  await expect
    .poll(() => player.evaluate((v) => (v as unknown as { readyState: number }).readyState))
    .toBeGreaterThan(0)
  await shot(page, "generated-player")
  expect(ranges[0]).toBe("bytes=0-")
  expect(ranges.every((r) => r.startsWith("bytes="))).toBe(true)

  await player.evaluate((v) => {
    ;(v as unknown as Media).muted = true
  })
  await page.getByRole("button", { name: "play", exact: true }).focus()
  await page.keyboard.press("k")
  await expect
    .poll(() => player.evaluate((v) => (v as unknown as { paused: boolean }).paused))
    .toBe(false)
  await page.keyboard.press("k")
  await expect
    .poll(() => player.evaluate((v) => (v as unknown as { paused: boolean }).paused))
    .toBe(true)
  await player.evaluate((v) => {
    ;(v as unknown as Media).currentTime = 0
  })
  await page.keyboard.press("ArrowRight")
  await expect
    .poll(() => player.evaluate((v) => (v as unknown as Media).currentTime))
    .toBeGreaterThan(2)
})

// Scenario: a video still at the provider says it is queued or being generated, with no player; one that failed says
// why the provider refused it.
test("a generated video queued, running or failed says where it stands", async ({ page }) => {
  await fakeServer(page, generations)

  await page.goto("/studio/generated/vgen_queued")
  await expect(page.getByRole("alert", { name: "Progress" })).toContainText(/queued/i)
  await expect(page.getByTestId("generated-player")).toHaveCount(0)
  await shot(page, "generated-queued")

  await page.goto("/studio/generated/vgen_running")
  await expect(page.getByRole("alert", { name: "Progress" })).toContainText(/being generated/i)
  await shot(page, "generated-running")

  await page.goto("/studio/generated/vgen_failed")
  const alert = page.getByRole("alert")
  await expect(alert).toContainText("Moderation refused the video")
  await expect(alert).toContainText("the video may contain sensitive content")
  await shot(page, "generated-failed")
})

// Scenario: with no generated video yet, the kind Generated says how one is made.
test("the kind Generated says how a video is made when there is none", async ({ page }) => {
  await fakeServer(page, [])
  await page.goto("/studio")

  await expect(cards(page)).toHaveCount(1)
  await chooseKind(page, "Generated")
  await expect(page.getByText(/No generated videos yet/)).toBeVisible()
  await shot(page, "generated-empty")
})
