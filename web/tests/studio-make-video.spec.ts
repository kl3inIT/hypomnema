import { readFileSync } from "node:fs"
import { fileURLToPath } from "node:url"

import { expect, test, type Page, type Route } from "@playwright/test"

import { shot } from "./shot.js"

// Making a video from a prompt in the Studio (issue #2505), built, against a fake client API that plays the provider,
// on a phone and a desktop: the kind Generated has "Make a video"; its form shows what the model takes, the estimate,
// refuses an input the model does not take, sends the request; the new video is in the list at once, queued, then
// running, then ready, and plays; one the provider refused says why in plain words. No provider is asked: the MP4 is
// a real H.264 clip the node's writer made (fixtures/take).

const clip = readFileSync(fileURLToPath(new URL("./fixtures/take/seg-001.mp4", import.meta.url)))
const small = fileURLToPath(new URL("../public/icon-192x192.png", import.meta.url))
const frame = fileURLToPath(new URL("../public/icon-512x512.png", import.meta.url))
const poster = readFileSync(frame)

const model = "doubao-seedance-2-5-260628"
const prompt = "Một con diều đỏ bay trên cánh đồng lúa lúc hoàng hôn, máy quay lùi chậm"

const providers = {
  providers: [
    {
      provider: "seedance",
      on: true,
      state: "ready",
      model,
      default_model: model,
      keys: [{ name: "video-seedance" }],
      capabilities: {
        name: "Seedance 2.5",
        known: true,
        resolutions: ["480p", "720p", "1080p"],
        ratios: ["16:9", "9:16", "4:3", "3:4", "1:1", "21:9", "adaptive"],
        frame_ratios: ["adaptive"],
        min_duration: 4,
        max_duration: 12,
        audio: true,
        seed: true,
        first_frame: true,
        prices: [
          { resolution: "480p", usd_per_million_tokens: 10 },
          { resolution: "720p", usd_per_million_tokens: 10 },
          { resolution: "1080p", usd_per_million_tokens: 11 },
        ],
      },
    },
  ],
}

type State = "queued" | "running" | "succeeded" | "failed"

const refused =
  "OutputVideoSensitiveContentDetected: The request failed because the output video may contain sensitive information. Request ID: 0217"

// Provider is the fake's video at the provider: what was asked, and the state the test moves it to.
type Provider = {
  asked?: Record<string, unknown>
  state: State
  // answer holds the POST's answer until the test lets it go, to see the form submitting.
  answer?: Promise<void>
}

const at = new Date(Date.UTC(2026, 11, 9, 10, 0)).toISOString()

function generation(p: Provider) {
  const done = p.state === "succeeded"
  const asked = p.asked ?? {}

  return {
    id: "vgen_new",
    state: p.state,
    provider: "seedance",
    model,
    prompt,
    duration: asked.duration,
    resolution: asked.resolution,
    ratio: asked.ratio,
    audio: asked.audio,
    ...(asked.seed === undefined ? {} : { requested_seed: asked.seed }),
    images: asked.images ? [{ role: "first_frame", mime_type: "image/png", bytes: 1000 }] : [],
    task_id: "cgt-20261209",
    requested_by: "owner",
    poll_failures: 0,
    expires_at: at,
    completion_tokens: done ? 108_900 : 0,
    file_bytes: done ? clip.length : 0,
    thumbnail: done,
    created_at: at,
    updated_at: at,
    ...(done
      ? {
          seed: asked.seed ?? 78674,
          cost_usd: 1.089,
          video_seconds: 5,
          video_resolution: "720p",
          // Adaptive keeps the square first frame's ratio.
          video_ratio: asked.ratio === "adaptive" && asked.images ? "1:1" : (asked.ratio ?? "16:9"),
          finished_at: at,
        }
      : {}),
    ...(p.state === "failed" ? { error: refused, finished_at: at } : {}),
  }
}

async function fakeServer(page: Page, p: Provider) {
  await page.addInitScript({ content: "localStorage.setItem('hypomnema.token', 'secret')" })
  await page.route("**/api/v1/**", async (route: Route) => {
    const request = route.request()
    const url = new URL(request.url())
    const path = url.pathname.replace("/api/v1", "")
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (path === "/gateway/video") return json(providers)
    if (path === "/video/generations" && request.method() === "POST") {
      const asked = request.postDataJSON() as Record<string, unknown>
      // As the control plane does, the fake refuses what Ark refuses after the task is paid for: Seedance 2.5 with a
      // first frame takes only adaptive (Ark's Seedance 2.5 guide, 2.5_compatibility).
      if (asked.images && asked.ratio !== undefined && asked.ratio !== "adaptive") {
        return json(
          {
            code: "invalid",
            message: `invalid video request: Seedance 2.5 (${model}) keeps the first frame's ratio: ask adaptive, not ${String(asked.ratio)}`,
          },
          400,
        )
      }
      p.asked = asked
      await p.answer

      return json(generation(p), 201)
    }
    if (path.endsWith("/thumbnail.jpg")) {
      return route.fulfill({ status: 200, contentType: "image/png", body: poster })
    }
    if (path === "/video/generations/vgen_new/video.mp4") {
      return route.fulfill({
        status: 200,
        headers: { "content-type": "video/mp4", "accept-ranges": "bytes" },
        body: clip,
      })
    }
    if (path === "/video/generations/vgen_new") return json(generation(p))
    if (path === "/studio/items") {
      const g = generation(p)
      const data = p.asked
        ? [
            {
              kind: "generated",
              id: g.id,
              title: prompt,
              bot: "owner",
              created_at: at,
              length_ms: g.state === "succeeded" ? 5000 : 0,
              state: g.state,
              model,
              ...(g.completion_tokens ? { tokens: g.completion_tokens } : {}),
              ...(g.state === "succeeded"
                ? { thumbnail: "/api/v1/video/generations/vgen_new/thumbnail.jpg" }
                : {}),
              ...(g.error ? { error: g.error } : {}),
            },
          ]
        : []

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
      default:
        return json({ data: [] })
    }
  })
}

type Media = { muted: boolean; currentTime: number; play: () => Promise<void>; pause: () => void }

async function chooseGenerated(page: Page) {
  await page
    .getByRole("radio", { name: "Generated" })
    .or(page.getByRole("button", { name: "Generated", exact: true }))
    .click()
}

// Scenario: the owner opens the Studio's kind Generated, empty, and makes a 5 s video from the form: the model's
// inputs and the estimate show; a first frame too small is refused with the reason and Generate waits; with a
// frame it takes, 16:9 is refused, as Seedance 2.5 keeps the frame's ratio, until Adaptive is chosen; Generate asks; the video is in the list at once as queued, then running, then ready with its
// tokens, and plays on its page.
test("the owner makes a 5 s video and sees it queued, running, then playing", async ({ page }) => {
  let release = () => {}
  const p: Provider = { state: "queued", answer: new Promise<void>((r) => (release = r)) }
  await fakeServer(page, p)
  await page.goto("/studio")

  await chooseGenerated(page)
  await expect(page.getByText(/No generated videos yet/)).toBeVisible()
  await page.getByRole("button", { name: "Make a video" }).last().click()

  const dialog = page.getByRole("dialog", { name: "Make a video" })
  await expect(dialog.getByRole("combobox", { name: "Model" })).toContainText("Seedance 2.5")
  await expect(dialog.getByRole("spinbutton", { name: "Seconds" })).toHaveValue("5")
  await expect(dialog.getByTestId("estimate")).toContainText("About 108,000 tokens · $1.08")
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeDisabled()
  await shot(page, "form-empty")

  await dialog.getByRole("textbox", { name: "Prompt" }).fill(prompt)
  await dialog.getByRole("textbox", { name: "Seed" }).fill("42")
  // A file that is not an image is refused by its type before it is read (Kibo UI's dropzone, issue #2531).
  await dialog.getByLabel("First frame (optional)").setInputFiles({
    name: "notes.txt",
    mimeType: "text/plain",
    buffer: Buffer.from("not an image"),
  })
  await expect(dialog.getByText("notes.txt is not a PNG, JPEG or WebP image.")).toBeVisible()
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeDisabled()
  await shot(page, "form-frame-not-image")

  await dialog.getByLabel("First frame (optional)").setInputFiles(small)
  await expect(
    dialog.getByText("The image is 192×192; the provider takes 300 to 6000 pixels a side."),
  ).toBeVisible()
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeDisabled()
  await shot(page, "form-refused")

  await dialog.getByLabel("First frame (optional)").setInputFiles(frame)
  await expect(dialog.getByText("icon-512x512.png · 512×512")).toBeVisible()
  await expect(
    dialog.getByText("Seedance 2.5 keeps the first frame's ratio; choose Adaptive, not 16:9."),
  ).toBeVisible()
  await expect(dialog.getByRole("button", { name: "Generate" })).toBeDisabled()
  await dialog.getByRole("button", { name: "Adaptive" }).click()
  await expect(dialog.getByRole("alert")).toHaveCount(0)
  await expect(dialog.getByTestId("estimate")).toContainText("About 108,000 tokens · $1.08")
  await shot(page, "form-filled")

  await dialog.getByRole("button", { name: "Generate" }).click()
  await expect(dialog.getByRole("button", { name: "Asking…" })).toBeDisabled()
  await shot(page, "form-submitting")
  release()

  await expect(dialog).toBeHidden()
  expect(p.asked).toMatchObject({
    prompt,
    provider: "seedance",
    resolution: "720p",
    ratio: "adaptive",
    duration: 5,
    audio: true,
    seed: 42,
    images: [{ role: "first_frame", mime_type: "image/png" }],
  })

  const card = page.getByRole("article", { name: prompt })
  await expect(card).toContainText("Queued")
  await shot(page, "list-queued")

  p.state = "running"
  await expect(card).toContainText("Generating", { timeout: 10_000 })
  await shot(page, "list-running")

  p.state = "succeeded"
  await expect(card).toContainText("Ready", { timeout: 10_000 })
  await expect(card).toContainText("108,900 tokens")
  await shot(page, "list-ready")

  await page.getByRole("link", { name: prompt }).click()
  const player = page.getByTestId("generated-player")
  await player.evaluate((v) => {
    const media = v as unknown as Media
    media.muted = true

    return media.play()
  })
  await expect
    .poll(() => player.evaluate((v) => (v as unknown as Media).currentTime))
    .toBeGreaterThan(0)
  await player.evaluate((v) => (v as unknown as Media).pause())
  const details = page.getByRole("complementary", { name: "Details" })
  await expect(details).toContainText("108,900 · $1.09")
  await expect(details).toContainText("42")
  await shot(page, "playing")
})

// Scenario: the provider refused the video it made: the page says so in plain words with what to do, its answer
// folded below; "Make again" opens the form with the same settings.
test("a video the provider refused says why in plain words and can be made again", async ({
  page,
}) => {
  const p: Provider = {
    state: "failed",
    asked: { duration: 6, resolution: "480p", ratio: "9:16", audio: false, seed: 7 },
  }
  await fakeServer(page, p)
  await page.goto("/studio/generated/vgen_new")

  const alert = page.getByRole("alert")
  await expect(alert).toContainText("Moderation refused the video")
  await expect(alert).toContainText(/try another seed/i)
  await alert.getByText("The provider's answer").click()
  await expect(alert).toContainText("OutputVideoSensitiveContentDetected")
  await shot(page, "failed")

  await page.getByRole("button", { name: "Make again" }).click()
  const dialog = page.getByRole("dialog", { name: "Make again" })
  await expect(dialog.getByRole("textbox", { name: "Prompt" })).toHaveValue(prompt)
  await expect(dialog.getByRole("spinbutton", { name: "Seconds" })).toHaveValue("6")
  await expect(dialog.getByRole("textbox", { name: "Seed" })).toHaveValue("7")
  await expect(dialog.getByTestId("estimate")).toContainText("About 57,645 tokens · $0.58")
  await shot(page, "make-again")
})
