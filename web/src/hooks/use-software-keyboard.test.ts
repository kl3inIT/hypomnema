import { describe, expect, it, vi } from "vitest"

import { createSoftwareKeyboardStore } from "./use-software-keyboard"

function makeFakeWindow(innerHeight: number, initialHeight: number, width = 390) {
  let height = initialHeight
  const target = new EventTarget()
  const viewport = Object.defineProperties(target, {
    width: { get: () => width, configurable: true },
    height: { get: () => height, configurable: true },
    scale: { value: 1, configurable: true },
  }) as unknown as VisualViewport

  return {
    win: {
      innerHeight,
      visualViewport: viewport,
      navigator: {} as Navigator,
    },
    resize(nextHeight: number) {
      height = nextHeight
      target.dispatchEvent(new Event("resize"))
    },
  }
}

describe("createSoftwareKeyboardStore", () => {
  it("reports open when visualViewport shrinks by more than 150px and closed when restored", () => {
    const { win, resize } = makeFakeWindow(844, 844)
    const store = createSoftwareKeyboardStore(win)
    const listener = vi.fn<() => void>()
    const unsubscribe = store.subscribe(listener)

    expect(store.getSnapshot()).toBe(false)

    resize(500)
    expect(store.getSnapshot()).toBe(true)
    expect(listener).toHaveBeenCalledTimes(1)

    resize(844)
    expect(store.getSnapshot()).toBe(false)
    expect(listener).toHaveBeenCalledTimes(2)

    unsubscribe()
  })

  it("ignores small viewport changes such as browser toolbar collapse", () => {
    const { win, resize } = makeFakeWindow(844, 844)
    const store = createSoftwareKeyboardStore(win)
    const unsubscribe = store.subscribe(() => {})

    resize(780)
    expect(store.getSnapshot()).toBe(false)

    unsubscribe()
  })

  it("gives the visible height only while the keyboard is open and the page is not zoomed", () => {
    const { win, resize } = makeFakeWindow(664, 664)
    const store = createSoftwareKeyboardStore(win)
    const unsubscribe = store.subscribe(() => {})

    expect(store.getVisibleHeight()).toBeUndefined()

    resize(364.4)
    expect(store.getVisibleHeight()).toBe(364)

    Object.defineProperty(win.visualViewport, "scale", { value: 2, configurable: true })
    expect(store.getVisibleHeight()).toBeUndefined()

    Object.defineProperty(win.visualViewport, "scale", { value: 1, configurable: true })
    resize(664)
    expect(store.getVisibleHeight()).toBeUndefined()

    unsubscribe()
  })
})
