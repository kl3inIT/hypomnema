import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { fireEvent, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test, vi } from "vitest"

import type {
  VideoGeneration,
  VideoModelCapabilities,
  VideoProviderLink,
} from "@/api/generated/types.gen"

import { plain } from "./generate-state"
import { GenerateVideo } from "./generate-video"

// The Studio's "Make a video" form (issues #2505 and #2570): the model's capabilities hide what it does not take and
// refuse, with the reason, what it is asked for out of them (row 2); the estimate before Generate (row 3); Generate
// sends the request (row 4); "Make again" keeps the settings and the files (row 5); a provider's refusal in plain
// words (row 6); the mode a video starts from and its files, Auto length and the draft (issue #2570).

afterEach(() => {
  vi.unstubAllGlobals()
})

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const seedance25: VideoModelCapabilities = {
  name: "Seedance 2.5",
  known: true,
  resolutions: ["480p", "720p", "1080p", "4k"],
  ratios: ["16:9", "9:16", "4:3", "3:4", "1:1", "21:9", "adaptive"],
  frame_ratios: ["adaptive"],
  min_duration: 4,
  max_duration: 30,
  auto_duration: true,
  audio: true,
  seed: true,
  modes: ["text", "first_frame", "first_last_frame", "references"],
  references: { images: 30, videos: 10, audios: 10, longest_seconds: 30, audio_alone: true },
  draft: true,
  final_resolutions: ["1080p", "4k"],
  tasks: ["reference", "edit", "extend"],
  prices: [
    { resolution: "480p", usd_per_million_tokens: 10 },
    { resolution: "720p", usd_per_million_tokens: 10 },
    { resolution: "1080p", usd_per_million_tokens: 11 },
  ],
}

const link = (
  model: string,
  capabilities: Partial<VideoModelCapabilities> = {},
): VideoProviderLink => ({
  provider: "seedance",
  on: true,
  state: "ready",
  model,
  default_model: "doubao-seedance-2-5-260628",
  keys: [{ name: "video-seedance" }],
  capabilities: { ...seedance25, ...capabilities },
})

function made(more: Partial<VideoGeneration> = {}): VideoGeneration {
  return {
    id: "vgen_new",
    state: "queued",
    provider: "seedance",
    model: "doubao-seedance-2-5-260628",
    prompt: "A cat surfing at sunset",
    mode: "text",
    draft: false,
    inputs: [],
    task_id: "cgt-1",
    requested_by: "owner",
    poll_failures: 0,
    expires_at: "2026-12-11T09:00:00Z",
    completion_tokens: 0,
    file_bytes: 0,
    thumbnail: false,
    created_at: "2026-12-09T09:00:00Z",
    updated_at: "2026-12-09T09:00:00Z",
    ...more,
  }
}

// serve answers the providers with the link, and a POST /video/generations with refused or a queued video; the
// bodies posted are kept. A video's kept input is answered from files, by its place.
function serve(l: VideoProviderLink, refused?: string, files: Uint8Array<ArrayBuffer>[] = []) {
  const posted: Record<string, unknown>[] = []
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const request =
      typeof input === "string" ? new Request(new URL(input, "http://x")) : (input as Request)
    const path = new URL(request.url).pathname.replace("/api/v1", "")

    const kept = /^\/video\/generations\/[^/]+\/inputs\/(\d+)$/.exec(path)
    if (kept) return new Response(files[Number(kept[1])])

    if (path === "/gateway/video") return json({ providers: [l] })
    if (path === "/video/generations" && request.method === "POST") {
      posted.push((await request.json()) as Record<string, unknown>)

      return refused ? json({ code: "invalid", message: refused }, 400) : json(made(), 201)
    }

    return json({ data: [] })
  })

  return posted
}

function open(from?: VideoGeneration) {
  const onMade = vi.fn<(g: VideoGeneration) => void>()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <GenerateVideo open onOpenChange={() => undefined} from={from} onMade={onMade} />
    </QueryClientProvider>,
  )

  return onMade
}

const generate = () => screen.getByRole("button", { name: "Generate" })

// choice is one answer of a toggle group, a pressed button when chosen.
const choice = (name: string) => screen.getByRole("button", { name })

test("the form shows only what the model takes and estimates the cost", async () => {
  const user = userEvent.setup()
  serve(
    link("doubao-seedance-2-0-fast-260128", {
      name: "Seedance 2.0 Fast",
      resolutions: ["480p", "720p"],
    }),
  )
  open()

  await screen.findByRole("combobox", { name: "Model" })
  expect(screen.getByRole("combobox", { name: "Model" })).toHaveTextContent("Seedance 2.0 Fast")
  const resolution = screen.getByRole("group", { name: "Resolution" })
  expect(resolution).toHaveTextContent("480p")
  expect(resolution).not.toHaveTextContent("1080p")
  expect(choice("720p")).toHaveAttribute("aria-pressed", "true")
  expect(choice("16:9")).toHaveAttribute("aria-pressed", "true")
  expect(screen.getByRole("spinbutton", { name: "Seconds" })).toHaveValue(5)
  expect(screen.getByRole("textbox", { name: "Seed" })).toHaveValue("")
  expect(screen.getByRole("switch", { name: "Sound" })).toBeChecked()

  // 5 s at 720p: 1280 × 720 × 24 × 5 / 1024 tokens, at the model's price.
  expect(screen.getByTestId("estimate")).toHaveTextContent("About 108,000 tokens · $1.08")
  await user.click(choice("480p"))
  expect(screen.getByTestId("estimate")).toHaveTextContent("About 48,038 tokens · $0.48")
  // Ark's size of the ratio: 21:9 at 480p is 992 × 432, not 16:9's 854 × 480.
  await user.click(choice("21:9"))
  expect(screen.getByTestId("estimate")).toHaveTextContent("About 50,220 tokens · $0.50")

  expect(generate()).toBeDisabled()
  await user.type(screen.getByRole("textbox", { name: "Prompt" }), "A kite")
  expect(generate()).toBeEnabled()
})

test("a model without sound or a known price hides the switch and says the price is not known", async () => {
  serve(
    link("ep-20261026142005-2gr72", {
      name: "ep-20261026142005-2gr72",
      known: false,
      audio: false,
      prices: [],
    }),
  )
  open()

  await screen.findByRole("combobox", { name: "Model" })
  expect(screen.queryByRole("switch", { name: "Sound" })).toBeNull()
  expect(screen.getByTestId("estimate")).toHaveTextContent(
    "About 108,000 tokens; the price of ep-20261026142005-2gr72 is not known",
  )
})

test("an input the model does not take is refused with its reason, never dropped", async () => {
  const user = userEvent.setup()
  serve(link("doubao-seedance-2-5-260628"))
  open()

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  const seconds = screen.getByRole("spinbutton", { name: "Seconds" })
  await user.clear(seconds)
  await user.type(seconds, "3")
  expect(screen.getByText("Seedance 2.5 makes 4 to 30 seconds; Auto lets it choose.")).toBeVisible()
  expect(generate()).toBeDisabled()

  await user.clear(seconds)
  await user.type(seconds, "5")
  await user.type(screen.getByRole("textbox", { name: "Seed" }), "-1")
  expect(screen.getByText(/A seed is a whole number from 0 to 2,147,483,647/)).toBeVisible()
  expect(generate()).toBeDisabled()
  await user.clear(screen.getByRole("textbox", { name: "Seed" }))

  // A first frame smaller than the provider takes (LobeChat's Seedance limits: 300 to 6000 pixels a side).
  vi.stubGlobal("createImageBitmap", async () => ({
    width: 192,
    height: 192,
    close: () => undefined,
  }))
  const png = new File([new Uint8Array([137, 80, 78, 71])], "icon.png", { type: "image/png" })
  await user.click(choice("First frame"))
  await user.upload(screen.getByLabelText("First frame"), png)
  expect(
    await screen.findByText("The image is 192×192; the provider takes 300 to 6000 pixels a side."),
  ).toBeVisible()
  expect(generate()).toBeDisabled()

  await user.click(screen.getByRole("button", { name: "Remove the first frame" }))
  expect(screen.getByText("Add the first frame.")).toBeVisible()
  expect(generate()).toBeDisabled()

  // An input of another mode is never sent: text only sends no frame.
  await user.click(choice("Text only"))
  expect(generate()).toBeEnabled()
})

// Seedance 2.5 keeps a first frame's ratio and takes only Adaptive with one (probe row 2, 400 TaskTypeConstraint):
// choosing a frame mode switches the form's 16:9 to Adaptive rather than refuse it (issue #2570).
test("choosing a frame mode switches a fixed ratio to Adaptive", async () => {
  const user = userEvent.setup()
  serve(link("doubao-seedance-2-5-260628"))
  open()

  await screen.findByRole("textbox", { name: "Prompt" })
  expect(choice("16:9")).toHaveAttribute("aria-pressed", "true")
  await user.click(choice("First frame"))
  expect(choice("Adaptive")).toHaveAttribute("aria-pressed", "true")
  expect(screen.queryByRole("button", { name: "16:9" })).toBeNull()
  expect(screen.queryByText(/keeps the first frame's ratio/)).toBeNull()

  await user.click(choice("Text only"))
  await user.click(choice("9:16"))
  await user.click(choice("First and last frame"))
  expect(choice("Adaptive")).toHaveAttribute("aria-pressed", "true")
})

// Seedance 2.0 keeps any ratio with a frame: the ratio chosen stays.
test("Seedance 2.0 keeps a fixed ratio with a frame", async () => {
  const user = userEvent.setup()
  serve(
    link("doubao-seedance-2-0-260128", { name: "Seedance 2.0", frame_ratios: seedance25.ratios }),
  )
  open()

  await user.click(await screen.findByRole("button", { name: "9:16" }))
  await user.click(choice("First frame"))
  expect(choice("9:16")).toHaveAttribute("aria-pressed", "true")
})

// Kibo UI's dropzone (issue #2531) refuses a file that is not a PNG, JPEG or WebP image by its type, before it is
// read, and says so with its name; Generate waits until another is chosen or the frame removed.
test("a first frame that is not an image is refused by its type before it is read", async () => {
  const user = userEvent.setup({ applyAccept: false })
  serve(link("doubao-seedance-2-5-260628"))
  open()
  const read = vi.fn<() => Promise<{ width: number; height: number; close: () => void }>>(
    async () => ({ width: 512, height: 512, close: () => undefined }),
  )
  vi.stubGlobal("createImageBitmap", read)

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  await user.click(choice("First frame"))
  const pdf = new File(["%PDF-1.7"], "brief.pdf", { type: "application/pdf" })
  await user.upload(screen.getByLabelText("First frame"), pdf)

  expect(await screen.findByText("brief.pdf is not a PNG, JPEG or WebP image.")).toBeVisible()
  expect(read).not.toHaveBeenCalled()
  expect(generate()).toBeDisabled()
  expect(screen.getByText(/Drop an image/).closest("button")).toHaveAttribute(
    "aria-invalid",
    "true",
  )

  const png = new File([new Uint8Array([137, 80, 78, 71])], "frame.png", { type: "image/png" })
  await user.upload(screen.getByLabelText("First frame"), png)
  expect(await screen.findByText("frame.png · 512×512")).toBeVisible()
  expect(screen.queryByText(/is not a PNG/)).toBeNull()
  expect(generate()).toBeEnabled()
})

test("Generate waits for the first frame being read, and never sends without it", async () => {
  const user = userEvent.setup()
  const posted = serve(link("doubao-seedance-2-5-260628"))
  const onMade = open()

  let decoded: (size: { width: number; height: number; close: () => void }) => void = () =>
    undefined
  vi.stubGlobal(
    "createImageBitmap",
    () =>
      new Promise((resolve) => {
        decoded = resolve
      }),
  )
  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  await user.click(choice("First frame"))
  const png = new File([new Uint8Array([137, 80, 78, 71])], "big.png", { type: "image/png" })
  await user.upload(screen.getByLabelText("First frame"), png)

  expect(generate()).toBeDisabled()
  expect(await screen.findByText("Reading the image…")).toBeVisible()
  screen.getByRole("textbox", { name: "Prompt" }).closest("form")!.requestSubmit()
  await new Promise((r) => setTimeout(r, 0))
  expect(posted).toEqual([])

  decoded({ width: 512, height: 512, close: () => undefined })
  await vi.waitFor(() => expect(generate()).toBeEnabled())
  await user.click(generate())

  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted).toHaveLength(1)
  expect(posted[0]).toMatchObject({
    mode: "first_frame",
    ratio: "adaptive",
    inputs: [{ role: "first_frame", mime_type: "image/png", data: "iVBORw==" }],
  })
})

test("Make again keeps the settings, and refuses one the model no longer takes", async () => {
  serve(
    link("doubao-seedance-2-0-fast-260128", {
      name: "Seedance 2.0 Fast",
      resolutions: ["480p", "720p"],
      frame_ratios: seedance25.ratios,
    }),
  )
  open(
    made({
      state: "succeeded",
      resolution: "1080p",
      ratio: "9:16",
      duration: 8,
      requested_seed: 42,
      audio: false,
      mode: "first_frame",
      inputs: [{ role: "first_frame", mime_type: "image/png", bytes: 10, kept: false }],
    }),
  )

  expect(await screen.findByRole("textbox", { name: "Prompt" })).toHaveValue(
    "A cat surfing at sunset",
  )
  expect(choice("9:16")).toHaveAttribute("aria-pressed", "true")
  expect(screen.getByRole("spinbutton", { name: "Seconds" })).toHaveValue(8)
  expect(screen.getByRole("textbox", { name: "Seed" })).toHaveValue("42")
  expect(screen.getByRole("switch", { name: "Sound" })).not.toBeChecked()
  expect(screen.getByText(/files of the video made before were not kept/)).toBeVisible()
  expect(screen.getByText("Seedance 2.0 Fast makes 480p, 720p, not 1080p.")).toBeVisible()
  expect(generate()).toBeDisabled()
})

test("Make again keeps the ratio and length Ark chose when none was asked", async () => {
  serve(link("doubao-seedance-2-5-260628"))
  open(made({ state: "succeeded", video_seconds: 8, video_ratio: "9:16" }))

  await screen.findByRole("textbox", { name: "Prompt" })
  expect(choice("Adaptive")).toHaveAttribute("aria-pressed", "true")
  expect(screen.getByRole("spinbutton", { name: "Seconds" })).toHaveValue(8)
})

test("Generate sends what was asked and the video is made", async () => {
  const user = userEvent.setup()
  const posted = serve(link("doubao-seedance-2-5-260628"))
  const onMade = open()

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "  A red kite  ")
  await user.click(choice("1:1"))
  await user.type(screen.getByRole("textbox", { name: "Seed" }), "42")
  await user.click(generate())

  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted).toEqual([
    {
      prompt: "A red kite",
      provider: "seedance",
      resolution: "720p",
      ratio: "1:1",
      duration: 5,
      audio: true,
      seed: 42,
    },
  ])
  expect(onMade.mock.calls[0]![0]).toMatchObject({ id: "vgen_new", state: "queued" })
})

test("a refusal of the provider is said in plain words, its answer folded below", async () => {
  const user = userEvent.setup()
  serve(
    link("doubao-seedance-2-5-260628"),
    "invalid video request: key video-seedance: HTTP 400 InputImageSensitiveContentDetected: The request failed because the input image may contain sensitive information.",
  )
  const onMade = open()

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  await user.click(generate())

  expect(await screen.findByText("Moderation refused the prompt or image")).toBeVisible()
  expect(screen.getByText("The provider's answer")).toBeVisible()
  expect(screen.getByText(/InputImageSensitiveContentDetected/)).toBeInTheDocument()
  expect(screen.getByText(/InputImageSensitiveContentDetected/)).not.toBeVisible()
  // Unfolded, the raw answer is shadcn's code block with its copy button (issue #2531).
  await user.click(screen.getByRole("button", { name: "The provider's answer" }))
  const answer = screen.getByRole("region", { name: "The provider's answer" })
  expect(answer).toHaveTextContent(/InputImageSensitiveContentDetected/)
  expect(within(answer).getByRole("button", { name: "Copy" })).toBeVisible()
  expect(onMade).not.toHaveBeenCalled()
})

test("Ark's codes in plain words", () => {
  expect(plain("QuotaExceeded: The request has exceeded the quota.")?.title).toBe(
    "A quota or rate limit was reached",
  )
  expect(plain("key video-seedance: HTTP 401 AuthenticationError: invalid")?.title).toBe(
    "The provider refused the key",
  )
  expect(
    plain("InvalidParameter: the image size 120x120 is out of range for first_frame")?.title,
  ).toBe("The image's size or ratio is out of range")
  expect(plain("OutputAudioSensitiveContentDetected.PolicyViolation: audio")?.title).toBe(
    "The sound track was refused",
  )
  expect(plain("the task expired")).toBeUndefined()
})

test("several first frames are refused with a message that asks for one", async () => {
  serve(link("doubao-seedance-2-5-260628"))
  open()
  await userEvent.setup().click(await screen.findByRole("button", { name: "First frame" }))
  const input = screen.getByLabelText("First frame")
  expect(input).not.toHaveAttribute("multiple")
  const a = new File(["a"], "a.png", { type: "image/png" })
  const b = new File(["b"], "b.png", { type: "image/png" })
  fireEvent.change(input, { target: { files: [a, b] } })

  expect(await screen.findByText("Choose one image.")).toBeVisible()
})

const bitmap = (width: number, height: number) => async () => ({
  width,
  height,
  close: () => undefined,
})

// clipsOf stands for the browser reading a clip's length: each audio or video element made reports seconds.
function clipsOf(seconds: number) {
  class Blobs extends URL {
    static override createObjectURL = () => "blob:file"
    static override revokeObjectURL = () => undefined
  }
  vi.stubGlobal("URL", Blobs)
  const make = document.createElement.bind(document)
  vi.spyOn(document, "createElement").mockImplementation(
    (tag: string, options?: ElementCreationOptions) => {
      const element = make(tag, options)
      if (element instanceof HTMLMediaElement) {
        Object.defineProperty(element, "duration", { value: seconds })
        queueMicrotask(() => element.onloadedmetadata?.(new Event("loadedmetadata")))
      }

      return element
    },
  )
}

test("references take several files, each with its role and number, in the order chosen", async () => {
  const user = userEvent.setup()
  const posted = serve(link("doubao-seedance-2-5-260628"))
  const onMade = open()
  vi.stubGlobal("createImageBitmap", bitmap(640, 640))
  clipsOf(4)

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A dance")
  await user.click(choice("References"))
  expect(screen.getByText("Add at least one reference file.")).toBeVisible()
  expect(generate()).toBeDisabled()

  const a = new File([new Uint8Array([1])], "a.png", { type: "image/png" })
  const b = new File([new Uint8Array([2])], "b.jpg", { type: "image/jpeg" })
  const song = new File([new Uint8Array([3])], "song.wav", { type: "audio/wav" })
  await user.upload(screen.getByLabelText("Reference files"), [a, song, b])

  const list = await screen.findByRole("list", { name: "Chosen references" })
  await vi.waitFor(() => expect(within(list).getByText("song.wav · 4.0 s")).toBeVisible())
  expect(within(list).getByText("image 1")).toBeVisible()
  expect(within(list).getByText("sound 1")).toBeVisible()
  expect(within(list).getByText("image 2")).toBeVisible()

  await user.click(screen.getByRole("button", { name: "Move b.jpg earlier" }))
  await user.click(screen.getByRole("button", { name: "Move b.jpg earlier" }))
  await vi.waitFor(() => expect(generate()).toBeEnabled())
  await user.click(generate())

  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted[0]).toMatchObject({
    mode: "references",
    ratio: "16:9",
    inputs: [
      { role: "reference_image", mime_type: "image/jpeg" },
      { role: "reference_image", mime_type: "image/png" },
      { role: "reference_audio", mime_type: "audio/wav", seconds: 4 },
    ],
  })
})

test("references the model does not take are refused with the reason", async () => {
  const user = userEvent.setup()
  serve(
    link("doubao-seedance-2-0-260128", {
      name: "Seedance 2.0",
      references: { images: 1, videos: 3, audios: 3, longest_seconds: 15, audio_alone: false },
    }),
  )
  open()
  vi.stubGlobal("createImageBitmap", bitmap(640, 640))
  clipsOf(4)

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A dance")
  await user.click(choice("References"))
  const song = new File([new Uint8Array([3])], "song.wav", { type: "audio/wav" })
  await user.upload(screen.getByLabelText("Reference files"), song)
  expect(
    await screen.findByText("This model needs an image or a video with a sound."),
  ).toBeVisible()
  expect(generate()).toBeDisabled()

  const a = new File([new Uint8Array([1])], "a.png", { type: "image/png" })
  const b = new File([new Uint8Array([2])], "b.png", { type: "image/png" })
  await user.upload(screen.getByLabelText("Reference files"), [a, b])
  expect(await screen.findByText("This model takes at most 1 reference images.")).toBeVisible()
  await user.click(screen.getByRole("button", { name: "Remove b.png" }))
  await vi.waitFor(() => expect(generate()).toBeEnabled())
})

test("an edit sends Ark's adaptive ratio and length, an extend its adaptive ratio and the length asked", async () => {
  const user = userEvent.setup()
  const posted = serve(link("doubao-seedance-2-5-260628"))
  const onMade = open()
  vi.stubGlobal("createImageBitmap", bitmap(640, 640))
  clipsOf(6)

  await user.type(
    await screen.findByRole("textbox", { name: "Prompt" }),
    "Replace the cat in video 1",
  )
  await user.click(choice("References"))
  await user.click(choice("Edit a video"))
  const a = new File([new Uint8Array([1])], "a.png", { type: "image/png" })
  await user.upload(screen.getByLabelText("Reference files"), a)
  expect(
    await screen.findByText("An edit takes the reference video it changes; add one."),
  ).toBeVisible()
  expect(generate()).toBeDisabled()

  const clip = new File([new Uint8Array([4])], "clip.mp4", { type: "video/mp4" })
  await user.upload(screen.getByLabelText("Reference files"), clip)
  expect(screen.queryByRole("button", { name: "16:9" })).toBeNull()
  expect(screen.getByRole("switch", { name: "Auto length" })).toHaveAttribute(
    "aria-disabled",
    "true",
  )
  expect(screen.getByText("As long as the video it edits.")).toBeVisible()
  await vi.waitFor(() => expect(generate()).toBeEnabled())
  await user.click(generate())

  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted[0]).toMatchObject({
    mode: "references",
    task: "edit",
    ratio: "adaptive",
    duration: -1,
  })

  await user.click(choice("Extend a video"))
  await user.click(screen.getByRole("switch", { name: "Auto length" }))
  fireEvent.change(screen.getByRole("spinbutton", { name: "Seconds" }), { target: { value: "8" } })
  await vi.waitFor(() => expect(generate()).toBeEnabled())
  await user.click(generate())

  await vi.waitFor(() => expect(posted).toHaveLength(2))
  expect(posted[1]).toMatchObject({ task: "extend", ratio: "adaptive", duration: 8 })
})

test("a model told no task shows no Task and sends none", async () => {
  const user = userEvent.setup()
  const posted = serve(link("doubao-seedance-2-0-260128", { name: "Seedance 2.0", tasks: [] }))
  const onMade = open()
  vi.stubGlobal("createImageBitmap", bitmap(640, 640))
  clipsOf(6)

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A dance")
  await user.click(choice("References"))
  expect(screen.queryByRole("button", { name: "Edit a video" })).toBeNull()
  const clip = new File([new Uint8Array([4])], "clip.mp4", { type: "video/mp4" })
  await user.upload(screen.getByLabelText("Reference files"), clip)
  await vi.waitFor(() => expect(generate()).toBeEnabled())
  await user.click(generate())

  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted[0]).not.toHaveProperty("task")
  expect(posted[0]).toMatchObject({ ratio: "16:9" })
})

// A video edited on Seedance 2.5, made again once the link is on a model told no task, keeps its task shown with
// the refusal, so Auto can be chosen there rather than Generate staying off for a reason not shown.
test("Make again of an edit on a model told no task shows it refused and can set Auto", async () => {
  const user = userEvent.setup()
  vi.stubGlobal("createImageBitmap", bitmap(640, 640))
  clipsOf(6)
  const posted = serve(
    link("doubao-seedance-2-0-260128", { name: "Seedance 2.0", tasks: [] }),
    undefined,
    [new Uint8Array([4])],
  )
  const onMade = open(
    made({
      state: "succeeded",
      mode: "references",
      task: "edit",
      ratio: "adaptive",
      duration: -1,
      inputs: [{ role: "reference_video", mime_type: "video/mp4", bytes: 1, kept: true }],
    }),
  )

  expect(
    await screen.findByText("Seedance 2.0 is told no task; choose Auto and say it in the prompt."),
  ).toBeVisible()
  expect(choice("Edit a video")).toHaveAttribute("aria-pressed", "true")
  expect(generate()).toBeDisabled()

  await user.click(choice("Auto"))
  await vi.waitFor(() => expect(generate()).toBeEnabled())
  await user.click(generate())
  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted[0]).not.toHaveProperty("task")
})

test("Auto length lets the model choose and is estimated at its longest", async () => {
  const user = userEvent.setup()
  const posted = serve(link("doubao-seedance-2-5-260628"))
  const onMade = open()

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  await user.click(screen.getByRole("switch", { name: "Auto length" }))
  expect(screen.getByRole("spinbutton", { name: "Seconds" })).toBeDisabled()
  expect(screen.getByText("Seedance picks 4–30 s.")).toBeVisible()
  expect(screen.getByTestId("estimate")).toHaveTextContent(/^Up to about/)

  await user.click(generate())
  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted[0]).toMatchObject({ duration: -1 })
})

test("a draft is made at 480p", async () => {
  const user = userEvent.setup()
  const posted = serve(link("doubao-seedance-2-5-260628"))
  const onMade = open()

  await user.type(await screen.findByRole("textbox", { name: "Prompt" }), "A kite")
  await user.click(choice("1080p"))
  await user.click(screen.getByRole("switch", { name: "480p draft first" }))
  expect(choice("480p")).toHaveAttribute("aria-pressed", "true")

  await user.click(screen.getByRole("button", { name: "Generate draft" }))
  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted[0]).toMatchObject({ draft: true, resolution: "480p" })
})

test("Make again restores the mode and every file", async () => {
  const user = userEvent.setup()
  vi.stubGlobal("createImageBitmap", bitmap(640, 640))
  const first = new Uint8Array([137, 80, 78, 71])
  const last = new Uint8Array([255, 216, 255])
  const posted = serve(link("doubao-seedance-2-5-260628"), undefined, [first, last])
  const onMade = open(
    made({
      state: "succeeded",
      mode: "first_last_frame",
      ratio: "adaptive",
      inputs: [
        { role: "first_frame", mime_type: "image/png", bytes: 4, kept: true },
        { role: "last_frame", mime_type: "image/jpeg", bytes: 3, kept: true },
      ],
    }),
  )

  expect(await screen.findByRole("button", { name: "First and last frame" })).toHaveAttribute(
    "aria-pressed",
    "true",
  )
  expect(await screen.findByText("first frame 1.png · 640×640")).toBeVisible()
  expect(await screen.findByText("last frame 2.jpeg · 640×640")).toBeVisible()

  await user.click(generate())
  await vi.waitFor(() => expect(onMade).toHaveBeenCalledOnce())
  expect(posted[0]).toMatchObject({
    mode: "first_last_frame",
    inputs: [
      { role: "first_frame", mime_type: "image/png", data: "iVBORw==" },
      { role: "last_frame", mime_type: "image/jpeg", data: "/9j/" },
    ],
  })
})
