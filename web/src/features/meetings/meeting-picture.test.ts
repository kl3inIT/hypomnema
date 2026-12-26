import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { pictureSize, takePicture } from "./meeting-picture"

// The picture an answer is asked with (issue #3006): the browser's own drawing is stood for by the size it is asked at.

const track = {} as MediaStreamTrack
const frame = (width: number, height: number) => {
  const close = vi.fn<() => void>()

  return { bitmap: { width, height, close } as unknown as ImageBitmap, close }
}

let encoded = "UElD"

beforeEach(() => {
  encoded = "UElD"
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({
    drawImage: () => undefined,
  } as unknown as RenderingContext)
  vi.spyOn(HTMLCanvasElement.prototype, "toDataURL").mockImplementation(function (
    this: HTMLCanvasElement,
  ) {
    return this.width === 320
      ? `data:image/jpeg;base64,${this.width}x${this.height}`
      : `data:image/jpeg;base64,${encoded}`
  })
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.useRealTimers()
})

describe("pictureSize", () => {
  it("fits a frame into Raven's box with its proportions", () => {
    expect(pictureSize(1920, 1080)).toEqual({ width: 1920, height: 1080 })
    expect(pictureSize(3840, 2160)).toEqual({ width: 1920, height: 1080 })
    expect(pictureSize(320, 180)).toEqual({ width: 640, height: 360 })
    // A tall window keeps its proportions and no side is made larger than its box.
    expect(pictureSize(400, 900)).toEqual({ width: 400, height: 900 })
  })
})

describe("takePicture", () => {
  it("takes one frame with a preview 320 wide and lets the frame go", async () => {
    const { bitmap, close } = frame(1920, 1080)
    const grabFrame = vi.fn<() => Promise<ImageBitmap>>(() => Promise.resolve(bitmap))

    expect(await takePicture(track, () => ({ grabFrame }))).toEqual({
      data: "UElD",
      preview: "data:image/jpeg;base64,320x180",
    })
    expect(grabFrame).toHaveBeenCalledOnce()
    expect(close).toHaveBeenCalledOnce()
  })

  it("gives none without a track, for an empty frame, one that fails, and one too large to send", async () => {
    const grab = (bitmap: Promise<ImageBitmap>) => () => ({ grabFrame: () => bitmap })

    expect(await takePicture(undefined)).toBeUndefined()
    expect(await takePicture(track, grab(Promise.resolve(frame(0, 0).bitmap)))).toBeUndefined()
    expect(await takePicture(track, grab(Promise.reject(new Error("muted"))))).toBeUndefined()

    encoded = "A".repeat(5_000_001)
    expect(
      await takePicture(track, grab(Promise.resolve(frame(1920, 1080).bitmap))),
    ).toBeUndefined()
  })

  it("does not wait for a late frame, and lets it go when it comes", async () => {
    vi.useFakeTimers()
    const { bitmap, close } = frame(1920, 1080)
    let come: (taken: ImageBitmap) => void = () => undefined
    const taken = takePicture(track, () => ({
      grabFrame: () => new Promise((resolve) => (come = resolve)),
    }))

    await vi.advanceTimersByTimeAsync(1_000)
    expect(await taken).toBeUndefined()
    come(bitmap)
    await vi.advanceTimersByTimeAsync(0)
    expect(close).toHaveBeenCalledOnce()
  })
})
