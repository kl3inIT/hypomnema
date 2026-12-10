import type {
  VideoGeneration,
  VideoGenerationRequest,
  VideoModelCapabilities,
  VideoProviderLink,
  VideoRatio,
  VideoResolution,
} from "@/api/generated/types.gen"

// What the Studio's "Make a video" form works out (issue #2505): its defaults, what the chosen model refuses and why,
// the estimate before Generate, the request it sends, and a provider's refusal in plain words.

// The form's values, as typed: the seed is text so that empty means a random one.
export type VideoForm = {
  prompt: string
  provider: VideoProviderLink["provider"]
  resolution: VideoResolution
  ratio: VideoRatio
  duration: string
  seed: string
  audio: boolean
}

// A first frame chosen, with what the form needs to check it.
export type Frame = { file: File; width: number; height: number }

const maxPrompt = 4000
const maxSeed = 2_147_483_647
const maxFrameBytes = 10 << 20

// Seedance takes a first frame of 300 to 6000 pixels a side, its width over its height from 0.4 to 2.5 (LobeChat
// packages/model-bank/src/aiModels/volcengine/video.ts, imageUrl).
const frameSides = { min: 300, max: 6000 }
const frameRatio = { min: 0.4, max: 2.5 }

// The defaults of issue #2505, row 1: 720p, 16:9, 5 seconds, a random seed, sound where the model makes it; a model
// that does not take one of them starts at its nearest.
export function defaults(link: VideoProviderLink): VideoForm {
  const c = link.capabilities

  return {
    prompt: "",
    provider: link.provider,
    resolution: c.resolutions.includes("720p") ? "720p" : (c.resolutions[0] ?? "720p"),
    ratio: c.ratios.includes("16:9") ? "16:9" : (c.ratios[0] ?? "16:9"),
    duration: String(Math.min(Math.max(5, c.min_duration), c.max_duration)),
    seed: "",
    audio: c.audio,
  }
}

// again is the form of "Make again" (row 5): the settings a generated video was asked with. Its first frame is not
// kept, so it is chosen again. A ratio a Bot or the CLI left to the model stays Adaptive, Ark's own default (its
// create-task reference, ratio), and a length left to it is the one Ark made.
export function again(g: VideoGeneration, link: VideoProviderLink): VideoForm {
  const base = defaults(link)

  return {
    ...base,
    prompt: g.prompt,
    resolution: (g.resolution as VideoResolution | undefined) || base.resolution,
    ratio: (g.ratio as VideoRatio | undefined) || leftToModel(link) || base.ratio,
    duration: String(g.duration ?? g.video_seconds ?? base.duration),
    seed: g.requested_seed === undefined ? "" : String(g.requested_seed),
    audio: g.audio ?? base.audio,
  }
}

const leftToModel = (link: VideoProviderLink): VideoRatio | undefined =>
  link.capabilities.ratios.includes("adaptive") ? "adaptive" : undefined

export type Field = "prompt" | "resolution" | "ratio" | "duration" | "seed" | "audio" | "frame"

// A Refusal is an input the model does not take, with the reason (row 2): the form says it and does not send, rather
// than drop the input (new-api #8446).
export type Refusal = { field: Field; reason: string }

const list = (xs: readonly string[]) => xs.join(", ")

export const ratioName = (r: VideoRatio) => (r === "adaptive" ? "Adaptive" : r)

function wholeNumber(text: string): number | undefined {
  return /^\d+$/.test(text.trim()) ? Number(text.trim()) : undefined
}

// refusals are what the chosen model does not take of the form, each with its reason.
export function refusals(form: VideoForm, c: VideoModelCapabilities, frame?: Frame): Refusal[] {
  const out: Refusal[] = []
  const refuse = (field: Field, reason: string) => out.push({ field, reason })

  if ([...form.prompt.trim()].length > maxPrompt) {
    refuse("prompt", `A prompt is at most ${maxPrompt.toLocaleString("en")} characters.`)
  }

  if (!c.resolutions.includes(form.resolution)) {
    refuse("resolution", `${c.name} makes ${list(c.resolutions)}, not ${form.resolution}.`)
  }

  if (!c.ratios.includes(form.ratio)) {
    refuse("ratio", `${c.name} makes ${list(c.ratios)}, not ${form.ratio}.`)
  } else if (frame && !c.frame_ratios.includes(form.ratio)) {
    refuse(
      "ratio",
      `${c.name} keeps the first frame's ratio; choose ${list(c.frame_ratios.map(ratioName))}, not ${form.ratio}.`,
    )
  }

  const seconds = wholeNumber(form.duration)
  if (seconds === undefined || seconds < c.min_duration || seconds > c.max_duration) {
    refuse("duration", `${c.name} makes ${c.min_duration} to ${c.max_duration} seconds.`)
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

  if (frame) {
    const { file, width, height } = frame
    const ratio = width / height

    if (!c.first_frame) refuse("frame", `${c.name} does not start from an image.`)
    else if (!file.type.startsWith("image/")) refuse("frame", `${file.name} is not an image.`)
    else if (file.size > maxFrameBytes) {
      refuse("frame", `The image is ${megabytes(file.size)}; the provider takes up to 10 MB.`)
    } else if (
      Math.min(width, height) < frameSides.min ||
      Math.max(width, height) > frameSides.max
    ) {
      refuse(
        "frame",
        `The image is ${width}×${height}; the provider takes ${frameSides.min} to ${frameSides.max} pixels a side.`,
      )
    } else if (ratio < frameRatio.min || ratio > frameRatio.max) {
      refuse(
        "frame",
        `The image is ${width}×${height}; the provider takes a width over height from 2:5 to 5:2.`,
      )
    }
  }

  return out
}

const megabytes = (bytes: number) => `${(bytes / (1 << 20)).toFixed(1)} MB`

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
}

// Estimate is what a video will cost before it is asked (row 3): its tokens by Ark's formula, width × height × 24
// frames × seconds / 1024 (new-api plugins/tasks/doubao/plugin.js:455-464), and its dollars where the model's price
// is known.
export type Estimate = { tokens: number; usd?: number }

export function estimate(form: VideoForm, c: VideoModelCapabilities): Estimate | undefined {
  const seconds = wholeNumber(form.duration)
  if (seconds === undefined || seconds === 0) return undefined

  const [width, height] = sizes[form.resolution][form.ratio === "adaptive" ? "16:9" : form.ratio]
  const tokens = Math.round((width * height * 24 * seconds) / 1024)
  const price = c.prices.find((p) => p.resolution === form.resolution)

  return price ? { tokens, usd: (price.usd_per_million_tokens * tokens) / 1e6 } : { tokens }
}

export const dollars = (usd: number) =>
  usd.toLocaleString("en", { style: "currency", currency: "USD", maximumFractionDigits: 2 })

export const tokenCount = (tokens: number) => tokens.toLocaleString("en")

// request is the body of POST /video/generations: only what the model takes, which refusals checked first; the
// first frame's bytes go as base64.
export function request(
  form: VideoForm,
  c: VideoModelCapabilities,
  frame?: { mime: string; base64: string },
): VideoGenerationRequest {
  const seed = wholeNumber(form.seed)

  return {
    prompt: form.prompt.trim(),
    provider: form.provider,
    resolution: form.resolution,
    ratio: form.ratio,
    duration: Number(form.duration),
    ...(c.audio ? { audio: form.audio } : {}),
    ...(seed === undefined ? {} : { seed }),
    ...(frame
      ? { images: [{ role: "first_frame", mime_type: frame.mime, data: frame.base64 }] }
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
      hint: "The provider takes an image of 300 to 6000 pixels a side, its width over height from 2:5 to 5:2, up to 10 MB.",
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
