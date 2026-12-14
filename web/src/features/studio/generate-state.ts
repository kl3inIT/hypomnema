import type {
  VideoGeneration,
  VideoGenerationRequest,
  VideoInputRole,
  VideoMode,
  VideoModelCapabilities,
  VideoProviderLink,
  VideoRatio,
  VideoReferenceTask,
  VideoResolution,
} from "@/api/generated/types.gen"

// What the Studio's "Make a video" form works out (issues #2505 and #2570): its defaults, the mode a video starts
// from and the files each takes, what the chosen model refuses and why, the estimate before Generate, the request it
// sends, and a provider's refusal in plain words. The modes, roles, limits and the refusals' words are kept alike
// with BeyondPilot#1156 (web/src/features/seedance/seedance-inputs-rules.ts), which builds the same for Seedance.

// The form's values, as typed: the seed is text so that empty means a random one.
export type VideoForm = {
  prompt: string
  provider: VideoProviderLink["provider"]
  mode: VideoMode
  resolution: VideoResolution
  ratio: VideoRatio
  duration: string
  // auto: Ark's duration -1, the model picks the length.
  auto: boolean
  seed: string
  audio: boolean
  // draft: a 480p draft first, made final from the result.
  draft: boolean
  // task: what the references do (Ark's omni_reference_task_type); auto lets Seedance tell it from the prompt.
  task: FormTask
}

export type FormTask = "auto" | VideoReferenceTask

// An Input is a file chosen for the video, with what the form read of it: an image's size, a clip's seconds.
export type Input = {
  key: string
  role: VideoInputRole
  file: File
  width?: number
  height?: number
  // seconds: a video's or a sound's length; null when it could not be read.
  seconds?: number | null
  reading: boolean
  // preview: an image's object URL for its thumbnail.
  preview?: string
  unreadable?: boolean
}

export const modes: VideoMode[] = ["text", "first_frame", "first_last_frame", "references"]

export const modeNames: Record<VideoMode, string> = {
  text: "Text only",
  first_frame: "First frame",
  first_last_frame: "First and last frame",
  references: "References",
}

export const modeHints: Record<VideoMode, string> = {
  text: "Seedance makes the video from the prompt alone.",
  first_frame: "The video opens on this image. The ratio follows the image.",
  first_last_frame: "The video opens on the first image and ends on the last.",
  references:
    "Seedance takes the look, motion or sound of these files. Name them in the prompt by kind and order: image 1, image 2, video 1, sound 1.",
}

export const taskNames: Record<FormTask, string> = {
  auto: "Auto",
  reference: "New video",
  edit: "Edit a video",
  extend: "Extend a video",
}

export const taskHints: Record<FormTask, string> = {
  auto: "Seedance tells from the prompt whether it makes a new video, edits a video or extends one.",
  reference: "A new video that follows the references.",
  edit: "Changes a reference video: it keeps that video's ratio and length.",
  extend: "Continues a reference video forward or backward: it keeps that video's ratio.",
}

// taskOf is the task the form sends: none in another mode or on a model that is told none.
const taskOf = (form: VideoForm, c: VideoModelCapabilities): VideoReferenceTask | undefined =>
  form.mode === "references" && form.task !== "auto" && c.tasks.includes(form.task)
    ? form.task
    : undefined

// keepsRatio says the video keeps its source's ratio, which Seedance 2.5 takes only as adaptive: an edit or an extend
// of a reference video (Ark's create-task reference, omni_reference_task_type).
const keepsRatio = (form: VideoForm, c: VideoModelCapabilities) => {
  const task = taskOf(form, c)

  return task === "edit" || task === "extend"
}

// keepsLength says the video keeps its source's length, which Seedance 2.5 takes only as duration -1: an edit.
export const keepsLength = (form: VideoForm, c: VideoModelCapabilities) =>
  taskOf(form, c) === "edit"

// ratiosOf are the ratios the form offers: those the model keeps a frame's or a source video's at, else every one.
export const ratiosOf = (form: VideoForm, c: VideoModelCapabilities): VideoRatio[] =>
  keepsRatio(form, c) ? ["adaptive"] : framed(form.mode) ? c.frame_ratios : c.ratios

// taskChoices are the tasks the picker offers: Auto, the model's, and the chosen one if the model takes none of it.
export const taskChoices = (task: FormTask, tasks: readonly VideoReferenceTask[]): FormTask[] =>
  task === "auto" || tasks.includes(task) ? ["auto", ...tasks] : ["auto", ...tasks, task]

// withTask sets the task: an edit or an extend keeps its source's ratio, and an edit its length, as Ark asks
// (ComfyUI comfy_api_nodes/nodes_bytedance.py _seedance2_build_request does the same).
export function withTask(form: VideoForm, task: FormTask): VideoForm {
  if (task === "edit") return { ...form, task, ratio: "adaptive", auto: true }
  if (task === "extend") return { ...form, task, ratio: "adaptive" }

  return { ...form, task }
}

export const framed = (mode: VideoMode) => mode === "first_frame" || mode === "first_last_frame"

// Ark's types and sizes (its create-task reference: images under 30 MB, videos 200 MB, sounds 15 MB; the control
// plane takes images of up to 20 MB, so two frames fit Ark's 64 MB body in Base64).
const imageTypes = ["image/png", "image/jpeg", "image/webp"]
const videoTypes = ["video/mp4", "video/quicktime"]
const audioTypes = ["audio/wav", "audio/x-wav", "audio/wave", "audio/mpeg"]
const maxBytes: Record<"image" | "video" | "audio", number> = {
  image: 20 << 20,
  video: 200 << 20,
  audio: 15 << 20,
}

// Every image Ark takes, frame or reference: 300 to 6000 pixels a side, its width over its height from 0.4 to 2.5.
const imageSides = { min: 300, max: 6000 }
const imageRatio = { min: 0.4, max: 2.5 }

// The shortest reference clip Ark takes, on every model.
export const shortestClip = 2

// The shortest video Seedance 2.5 edits.
const shortestEdit = 4

// Above this length, or at 4k, a video takes a long while and costs much, so the form says so.
export const longVideoSeconds = 15

const maxPrompt = 4000
const maxSeed = 2_147_483_647

const kindOf = (role: VideoInputRole) =>
  role === "reference_video" ? "video" : role === "reference_audio" ? "audio" : "image"

// referenceRole is the reference a file of this type is, or undefined when none takes it.
export function referenceRole(type: string): VideoInputRole | undefined {
  if (imageTypes.includes(type)) return "reference_image"
  if (videoTypes.includes(type)) return "reference_video"
  if (audioTypes.includes(type)) return "reference_audio"

  return undefined
}

const timed = (role: VideoInputRole) => role === "reference_video" || role === "reference_audio"

// The defaults of issue #2505, row 1: text only, 720p, 16:9, 5 seconds, a random seed, sound where the model makes
// it; a model that does not take one of them starts at its nearest.
export function defaults(link: VideoProviderLink): VideoForm {
  const c = link.capabilities

  return {
    prompt: "",
    provider: link.provider,
    mode: "text",
    resolution: c.resolutions.includes("720p") ? "720p" : (c.resolutions[0] ?? "720p"),
    ratio: c.ratios.includes("16:9") ? "16:9" : (c.ratios[0] ?? "16:9"),
    duration: String(Math.min(Math.max(5, c.min_duration), c.max_duration)),
    auto: false,
    seed: "",
    audio: c.audio,
    draft: false,
    task: "auto",
  }
}

// withMode switches the mode: a frame mode takes the ratios the model keeps a frame's at, so a fixed ratio it does
// not take there becomes Adaptive rather than a refusal (issue #2570, probe row 2).
export function withMode(form: VideoForm, mode: VideoMode, c: VideoModelCapabilities): VideoForm {
  if (!framed(mode) || c.frame_ratios.includes(form.ratio)) return { ...form, mode }

  const ratio: VideoRatio = c.frame_ratios.includes("adaptive")
    ? "adaptive"
    : (c.frame_ratios[0] ?? form.ratio)

  return { ...form, mode, ratio }
}

// withDraft turns the draft on or off: a draft is made at 480p.
export function withDraft(form: VideoForm, draft: boolean): VideoForm {
  return draft ? { ...form, draft, resolution: "480p" } : { ...form, draft }
}

// again is the form of "Make again" (row 5): the settings a generated video was asked with; its files are read back
// apart (inputUrl). A ratio a Bot or the CLI left to the model stays Adaptive, Ark's own default (its create-task
// reference, ratio), and a length left to it is the one Ark made.
export function again(g: VideoGeneration, link: VideoProviderLink): VideoForm {
  const base = defaults(link)
  const auto = g.duration === -1

  return {
    ...base,
    prompt: g.prompt,
    mode: g.mode,
    resolution: (g.resolution as VideoResolution | undefined) || base.resolution,
    ratio: (g.ratio as VideoRatio | undefined) || leftToModel(link) || base.ratio,
    duration: auto ? base.duration : String(g.duration ?? g.video_seconds ?? base.duration),
    auto,
    seed: g.requested_seed === undefined ? "" : String(g.requested_seed),
    audio: g.audio ?? base.audio,
    draft: g.draft,
    task: g.task ?? "auto",
  }
}

const leftToModel = (link: VideoProviderLink): VideoRatio | undefined =>
  link.capabilities.ratios.includes("adaptive") ? "adaptive" : undefined

// inputUrl is where a generated video's input is read from, for Make again.
export const inputUrl = (id: string, position: number) =>
  `/api/v1/video/generations/${encodeURIComponent(id)}/inputs/${position}`

export type Field =
  | "prompt"
  | "mode"
  | "resolution"
  | "ratio"
  | "duration"
  | "seed"
  | "audio"
  | "draft"
  | "task"
  | "inputs"

// A Refusal is an input the model does not take, with the reason (row 2): the form says it and does not send, rather
// than drop the input (new-api #8446).
export type Refusal = { field: Field; reason: string }

const list = (xs: readonly string[]) => xs.join(", ")

export const ratioName = (r: VideoRatio) => (r === "adaptive" ? "Adaptive" : r)

function wholeNumber(text: string): number | undefined {
  return /^\d+$/.test(text.trim()) ? Number(text.trim()) : undefined
}

// shown are the inputs a mode shows and sends: its frames in place, or the references in their order.
export function shown(mode: VideoMode, inputs: readonly Input[]): Input[] {
  if (mode === "text") return []
  if (mode === "references") return inputs.filter((i) => i.role.startsWith("reference_"))

  return [
    ...inputs.filter((i) => i.role === "first_frame"),
    ...(mode === "first_last_frame" ? inputs.filter((i) => i.role === "last_frame") : []),
  ]
}

// refusals are what the chosen model does not take of the form, each with its reason.
export function refusals(
  form: VideoForm,
  c: VideoModelCapabilities,
  inputs: readonly Input[] = [],
): Refusal[] {
  const out: Refusal[] = []
  const refuse = (field: Field, reason: string) => out.push({ field, reason })

  if ([...form.prompt.trim()].length > maxPrompt) {
    refuse("prompt", `A prompt is at most ${maxPrompt.toLocaleString("en")} characters.`)
  }

  if (!c.modes.includes(form.mode)) refuse("mode", "This model does not start from that.")

  if (!c.resolutions.includes(form.resolution)) {
    refuse("resolution", `${c.name} makes ${list(c.resolutions)}, not ${form.resolution}.`)
  }

  if (!c.ratios.includes(form.ratio)) {
    refuse("ratio", `${c.name} makes ${list(c.ratios)}, not ${form.ratio}.`)
  } else if (framed(form.mode) && !c.frame_ratios.includes(form.ratio)) {
    refuse(
      "ratio",
      `${c.name} keeps the first frame's ratio; choose ${list(c.frame_ratios.map(ratioName))}, not ${form.ratio}.`,
    )
  } else if (keepsRatio(form, c) && form.ratio !== "adaptive") {
    refuse("ratio", `An ${form.task} keeps its video's ratio; choose Adaptive.`)
  }

  if (form.mode === "references" && form.task !== "auto" && !c.tasks.includes(form.task)) {
    refuse("task", `${c.name} is told no task; choose Auto and say it in the prompt.`)
  }

  if (keepsLength(form, c) && !form.auto) {
    refuse("duration", "An edit keeps its video's length; turn Auto length on.")
  } else if (form.auto) {
    if (!c.auto_duration) refuse("duration", `${c.name} does not choose its length.`)
  } else {
    const seconds = wholeNumber(form.duration)
    if (seconds === undefined || seconds < c.min_duration || seconds > c.max_duration) {
      refuse(
        "duration",
        `${c.name} makes ${c.min_duration} to ${c.max_duration} seconds${c.auto_duration ? "; Auto lets it choose" : ""}.`,
      )
    }
  }

  if (form.seed.trim() !== "") {
    const seed = wholeNumber(form.seed)
    if (!c.seed) refuse("seed", `${c.name} takes no seed.`)
    else if (seed === undefined || seed > maxSeed) {
      refuse(
        "seed",
        `A seed is a whole number from 0 to ${maxSeed.toLocaleString("en")}; leave it empty for a random one.`,
      )
    }
  }

  if (form.audio && !c.audio) refuse("audio", `${c.name} makes no sound.`)

  if (form.draft && (!c.draft || form.resolution !== "480p")) {
    refuse("draft", "Only Seedance 2.5 makes a draft, and only at 480p.")
  }

  const why = inputsRefusal(form.mode, c, shown(form.mode, inputs), taskOf(form, c))
  if (why) refuse("inputs", why)

  return out
}

// inputsRefusal is the first reason the model will not take these inputs in this mode (BeyondPilot#1156's
// refusalFor and its words), or of one file, which the server refuses the same.
function inputsRefusal(
  mode: VideoMode,
  c: VideoModelCapabilities,
  items: readonly Input[],
  task?: VideoReferenceTask,
): string | undefined {
  for (const i of items) {
    const kind = kindOf(i.role)
    const { file } = i

    if (i.unreadable) return `${file.name} could not be read.`
    if (file.size > maxBytes[kind]) {
      return `${file.name} is ${megabytes(file.size)}; a ${kind} is taken up to ${megabytes(maxBytes[kind])}.`
    }
    if (kind === "image" && i.width !== undefined && i.height !== undefined) {
      const { width, height } = i
      if (Math.min(width, height) < imageSides.min || Math.max(width, height) > imageSides.max) {
        return `The image is ${width}×${height}; the provider takes ${imageSides.min} to ${imageSides.max} pixels a side.`
      }
      if (width / height < imageRatio.min || width / height > imageRatio.max) {
        return `The image is ${width}×${height}; the provider takes a width over height from 2:5 to 5:2.`
      }
    }
  }

  const count = (role: VideoInputRole) => items.filter((i) => i.role === role).length

  if (framed(mode)) {
    if (count("first_frame") !== 1) return "Add the first frame."
    if (mode === "first_last_frame" && count("last_frame") !== 1) return "Add the last frame."

    return undefined
  }

  if (mode !== "references") return undefined

  const r = c.references
  const [images, videos, audios] = [
    count("reference_image"),
    count("reference_video"),
    count("reference_audio"),
  ]

  if (images + videos + audios === 0) return "Add at least one reference file."
  if ((task === "edit" || task === "extend") && videos === 0) {
    return `An ${task} takes the reference video it changes; add one.`
  }
  if (images > r.images) return `This model takes at most ${r.images} reference images.`
  if (videos > r.videos) return `This model takes at most ${r.videos} reference videos.`
  if (audios > r.audios) return `This model takes at most ${r.audios} reference sounds.`
  if (audios > 0 && images + videos === 0 && !r.audio_alone) {
    return "This model needs an image or a video with a sound."
  }

  const clips = items.filter((i) => timed(i.role))
  if (clips.some((i) => !i.reading && i.seconds === null)) {
    return "The length of a clip could not be read. Remove it and choose it again."
  }

  for (const i of clips) {
    if (i.seconds == null) continue
    if (i.seconds < shortestClip) return `${i.file.name} is shorter than ${shortestClip} s.`
    if (task === "edit" && i.role === "reference_video" && i.seconds < shortestEdit) {
      return `${i.file.name} is shorter than ${shortestEdit} s, the shortest video Seedance edits.`
    }
    if (i.seconds > r.longest_seconds)
      return `${i.file.name} is longer than ${r.longest_seconds} s.`
  }

  const total = (role: VideoInputRole) =>
    items.filter((i) => i.role === role).reduce((sum, i) => sum + (i.seconds ?? 0), 0)

  if (total("reference_video") > r.longest_seconds) {
    return `The reference videos last more than ${r.longest_seconds} s together.`
  }
  if (total("reference_audio") > r.longest_seconds) {
    return `The reference sounds last more than ${r.longest_seconds} s together.`
  }

  return undefined
}

const megabytes = (bytes: number) => `${(bytes / (1 << 20)).toFixed(1)} MB`

// numbers are each reference's number among those of its kind, as the prompt names it: a PNG then a WAV are image 1
// and sound 1.
export function numbers(items: readonly Input[]): Map<string, number> {
  const counted = new Map<VideoInputRole, number>()
  const out = new Map<string, number>()
  for (const i of items) {
    const next = (counted.get(i.role) ?? 0) + 1
    counted.set(i.role, next)
    out.set(i.key, next)
  }

  return out
}

// moved moves one input a place earlier or later among those of the same mode.
export function moved(inputs: readonly Input[], key: string, by: -1 | 1): Input[] {
  const from = inputs.findIndex((i) => i.key === key)
  const isRef = (i: Input) => i.role.startsWith("reference_")
  let to = from + by
  while (to >= 0 && to < inputs.length && !isRef(inputs[to]!)) to += by
  if (from < 0 || to < 0 || to >= inputs.length) return [...inputs]
  const next = [...inputs]
  const [item] = next.splice(from, 1)
  next.splice(to, 0, item!)

  return next
}

// sizes are Ark's width × height of each resolution and ratio for Seedance 2.5 (its create-task reference, "不同宽高比
// 对应的宽高像素值"); Seedance 2.0 differs only at 480p 16:9 and 9:16 by a few pixels. Adaptive is sized at 16:9, as
// Ark picks it only when the video is made.
const sizes: Record<VideoResolution, Record<Exclude<VideoRatio, "adaptive">, [number, number]>> = {
  "480p": {
    "16:9": [854, 480],
    "4:3": [752, 560],
    "1:1": [640, 640],
    "3:4": [560, 752],
    "9:16": [480, 854],
    "21:9": [992, 432],
  },
  "720p": {
    "16:9": [1280, 720],
    "4:3": [1112, 834],
    "1:1": [960, 960],
    "3:4": [834, 1112],
    "9:16": [720, 1280],
    "21:9": [1470, 630],
  },
  "1080p": {
    "16:9": [1920, 1080],
    "4:3": [1664, 1248],
    "1:1": [1440, 1440],
    "3:4": [1248, 1664],
    "9:16": [1080, 1920],
    "21:9": [2206, 946],
  },
  "4k": {
    "16:9": [3840, 2160],
    "4:3": [3326, 2494],
    "1:1": [2880, 2880],
    "3:4": [2494, 3326],
    "9:16": [2160, 3840],
    "21:9": [4398, 1886],
  },
}

// Estimate is what a video will cost before it is asked (row 3; issue #2570, row 5): its tokens by Ark's formula,
// width × height × 24 frames × seconds / 1024 (new-api plugins/tasks/doubao/plugin.js:455-464), the seconds of the
// reference videos counted with the video's own (Ark's pricing page), and its dollars where the model's price is
// known. Auto is counted at the longest the model may pick, so it is never short of the bill.
export type Estimate = { tokens: number; usd?: number; seconds: number; auto: boolean }

export function estimate(
  form: VideoForm,
  c: VideoModelCapabilities,
  inputs: readonly Input[] = [],
): Estimate | undefined {
  const seconds = form.auto ? c.max_duration : wholeNumber(form.duration)
  if (seconds === undefined || seconds === 0) return undefined

  const resolution = form.draft ? "480p" : form.resolution
  const clips = shown(form.mode, inputs)
    .filter((i) => i.role === "reference_video")
    .reduce((sum, i) => sum + (i.seconds ?? 0), 0)
  const [width, height] = sizes[resolution][form.ratio === "adaptive" ? "16:9" : form.ratio]
  const tokens = Math.round((width * height * 24 * (seconds + clips)) / 1024)
  const price = c.prices.find((p) => p.resolution === resolution)

  return {
    tokens,
    seconds,
    auto: form.auto,
    ...(price ? { usd: (price.usd_per_million_tokens * tokens) / 1e6 } : {}),
  }
}

// heavy says a video takes Ark a long while and costs much: 4k, or longer than 15 s.
export const heavy = (form: VideoForm, c: VideoModelCapabilities) =>
  !form.draft &&
  (form.resolution === "4k" ||
    (form.auto ? c.max_duration : Number(form.duration)) > longVideoSeconds)

export const dollars = (usd: number) =>
  usd.toLocaleString("en", { style: "currency", currency: "USD", maximumFractionDigits: 2 })

export const tokenCount = (tokens: number) => tokens.toLocaleString("en")

// request is the body of POST /video/generations: only what the model takes, which refusals checked first, and only
// the files of the mode, each base64 with its role and a clip's seconds. A frame mode sends the ratio the form holds,
// which withMode made one the model takes with a frame; an edit or an extend says so, with the adaptive ratio and an
// edit's duration -1 that Ark takes for it, whatever the form held.
export function request(
  form: VideoForm,
  c: VideoModelCapabilities,
  files: { role: VideoInputRole; mime: string; base64: string; seconds?: number | null }[] = [],
): VideoGenerationRequest {
  const seed = wholeNumber(form.seed)
  const task = taskOf(form, c)

  return {
    prompt: form.prompt.trim(),
    provider: form.provider,
    ...(form.mode === "text" ? {} : { mode: form.mode }),
    resolution: form.draft ? "480p" : form.resolution,
    ...(task ? { task } : {}),
    ratio: keepsRatio(form, c) ? "adaptive" : form.ratio,
    duration: form.auto || keepsLength(form, c) ? -1 : Number(form.duration),
    ...(c.audio ? { audio: form.audio } : {}),
    ...(seed === undefined ? {} : { seed }),
    ...(form.draft ? { draft: true } : {}),
    ...(files.length
      ? {
          inputs: files.map((f) => ({
            role: f.role,
            mime_type: f.mime,
            data: f.base64,
            ...(f.seconds ? { seconds: f.seconds } : {}),
          })),
        }
      : {}),
  }
}

// base64 of a file's bytes, a part at a time so that no call takes too many arguments (../files/upload.ts).
export async function base64(file: Blob): Promise<string> {
  const bytes = new Uint8Array(await file.arrayBuffer())
  let text = ""
  for (let at = 0; at < bytes.length; at += 0x8000) {
    text += String.fromCharCode(...bytes.subarray(at, at + 0x8000))
  }

  return btoa(text)
}

// Plain is a provider's refusal in plain words, with what to do (row 6); the raw answer is shown folded below it.
export type Plain = { title: string; hint: string }

// The codes are Ark's (ModelArk's error codes page; ComfyUI comfy_api_nodes/nodes_bytedance.py:2569-2640 words the
// audio one); the hints follow BytePlus's own troubleshooting of its ComfyUI nodes.
const plainWords: { match: RegExp; plain: Plain }[] = [
  {
    match: /OutputAudioSensitiveContentDetected/,
    plain: {
      title: "The sound track was refused",
      hint: "The provider refused the sound it made, possibly as a copyright match; the picture was fine. Turn sound off, or change the prompt.",
    },
  },
  {
    match: /SensitiveContentDetected\.PolicyViolation/,
    plain: {
      title: "Refused for copyright",
      hint: "The provider's moderation thinks the prompt, image or video may break copyright. Change the prompt or the image.",
    },
  },
  {
    match: /SensitiveContentDetected\.PrivacyInformation/,
    plain: {
      title: "The image may show a real person",
      hint: "The provider refuses an image that may show a real person. Choose another image.",
    },
  },
  {
    match:
      /Input\w*SensitiveContentDetected|^SensitiveContentDetected|[^.\w]SensitiveContentDetected/,
    plain: {
      title: "Moderation refused the prompt or image",
      hint: "The provider's filter refused what was sent. Change the prompt or the image.",
    },
  },
  {
    match: /Output\w*SensitiveContentDetected/,
    plain: {
      title: "Moderation refused the video",
      hint: "The provider's filter refused the video it made; it sometimes refuses harmless videos. Try another seed, or change the prompt.",
    },
  },
  {
    match: /InvalidImageURL|image\b.*\b(size|ratio|aspect|width|height|pixel|dimension)/i,
    plain: {
      title: "The image's size or ratio is out of range",
      hint: "The provider takes an image of 300 to 6000 pixels a side, its width over height from 2:5 to 5:2, up to 20 MB.",
    },
  },
  {
    match:
      /QuotaExceeded|RateLimitExceeded|SetLimitExceeded|ServerOverloaded|RequestBurstTooFast|InflightBatchsizeExceeded|HTTP 429/,
    plain: {
      title: "A quota or rate limit was reached",
      hint: "The provider has no room for this request now, or the account's limit is used up. Wait and try again, or raise the limit in the provider's console.",
    },
  },
  {
    match: /ModelNotOpen/,
    plain: {
      title: "The model is not turned on for the key",
      hint: "Activate the model for this account in the provider's console.",
    },
  },
  {
    match: /AuthenticationError|AccessDenied|HTTP 401|HTTP 403/,
    plain: {
      title: "The provider refused the key",
      hint: "Check the key kept in the vault as video-seedance, and that it is a key of the provider's region.",
    },
  },
  {
    match: /InvalidParameter|MissingParameter/,
    plain: {
      title: "The provider refused a setting",
      hint: "One of the settings is not one this model takes. Its answer below names it.",
    },
  },
]

// plain words a provider's refusal; undefined when its code is not one the form knows, which shows the raw answer.
export function plain(raw: string | undefined): Plain | undefined {
  if (!raw) return undefined

  return plainWords.find((w) => w.match.test(raw))?.plain
}
