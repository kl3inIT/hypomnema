// The picture of the shared tab an answer is asked with (issue #3006), after Project Raven's captureScreenshotExcludingRaven
// (https://github.com/Laxcorp-Research/project-raven, src/main/claudeService.ts:868-913 at
// 9e8869c957a04bd1f09563863fc27eadd21e3371, MIT, Copyright (c) 2026 Laxcorp Software Design - FZCO): one frame at the
// press, at most 1920 wide, with a small preview; without a frame the answer is asked without a picture.

// maxWidth, minBox and previewWidth are Raven's (src/main/constants.ts).
const maxWidth = 1920
const minBox = { width: 640, height: 360 }
const previewWidth = 320
// frameWithinMs bounds the wait for a frame.
const frameWithinMs = 1_000
// maxBase64 is the largest picture the server takes, in characters of base64.
const maxBase64 = 5_000_000

// Picture is a picture as it is sent, in base64, and its preview as a data URL.
export type Picture = { data: string; preview: string }

type FrameGrabber = { grabFrame: () => Promise<ImageBitmap> }
type FrameSource = (track: MediaStreamTrack) => FrameGrabber

declare const ImageCapture: new (track: MediaStreamTrack) => FrameGrabber

// pictureSize fits a frame into Raven's box: at most 1920 wide, and no smaller than 640 by 360 on both sides.
export function pictureSize(width: number, height: number) {
  const down = Math.min(1, maxWidth / width)
  const scale = Math.min(
    Math.max(minBox.width, width * down) / width,
    Math.max(minBox.height, height * down) / height,
  )

  return { width: Math.round(width * scale), height: Math.round(height * scale) }
}

// takePicture takes one frame of a track; undefined when there is no track, no frame in time, an empty one, or one too
// large to send.
export async function takePicture(
  track: MediaStreamTrack | undefined,
  source: FrameSource = (t) => new ImageCapture(t),
): Promise<Picture | undefined> {
  if (!track) return undefined

  let late = false
  let timer: ReturnType<typeof setTimeout> | undefined
  try {
    const frame = await Promise.race([
      source(track)
        .grabFrame()
        .then((taken) => {
          if (late) taken.close()

          return taken
        }),
      new Promise<undefined>((resolve) => {
        timer = setTimeout(() => {
          late = true
          resolve(undefined)
        }, frameWithinMs)
      }),
    ])
    if (!frame) return undefined

    try {
      if (frame.width === 0 || frame.height === 0) return undefined
      const size = pictureSize(frame.width, frame.height)
      const data = drawn(frame, size).split(",")[1]
      if (!data || data.length > maxBase64) return undefined

      return {
        data,
        preview: drawn(frame, {
          width: previewWidth,
          height: Math.max(1, Math.round((previewWidth * frame.height) / frame.width)),
        }),
      }
    } finally {
      frame.close()
    }
  } catch {
    return undefined
  } finally {
    clearTimeout(timer)
  }
}

// drawn is a frame at a size as a JPEG data URL. Raven sends PNG; a call is mostly camera pictures, and a PNG of one
// at 1920 by 1080 with a camera's noise is about 6 MB of base64, over the server's bound, and a JPEG about 0.5 MB.
function drawn(frame: ImageBitmap, size: { width: number; height: number }) {
  const canvas = document.createElement("canvas")
  canvas.width = size.width
  canvas.height = size.height
  const context = canvas.getContext("2d")
  if (!context) return ""
  context.drawImage(frame, 0, 0, size.width, size.height)

  return canvas.toDataURL("image/jpeg", 0.9)
}
