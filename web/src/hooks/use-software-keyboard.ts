import { useSyncExternalStore } from "react"

// Software keyboard detection adapted from t3code's softwareKeyboard.ts and useSoftwareKeyboardOpen.ts
// (MIT, Copyright (c) 2026 T3 Tools Inc., https://github.com/pingdotgg/t3code; itself adapted from Ionic's
// keyboard assist, MIT, Copyright (c) 2015-present Drifty Co.).
type VirtualKeyboard = EventTarget & {
  readonly boundingRect: Pick<DOMRectReadOnly, "height">
  readonly overlaysContent: boolean
}

type KeyboardWindow = Pick<Window, "innerHeight" | "visualViewport"> & {
  readonly navigator: Navigator & { readonly virtualKeyboard?: VirtualKeyboard }
}

const KEYBOARD_THRESHOLD = 150

function viewportSnapshot(viewport: VisualViewport) {
  return {
    width: Math.round(viewport.width),
    height: Math.round(viewport.height),
    scale: viewport.scale,
  }
}

export function createSoftwareKeyboardStore(win: KeyboardWindow | undefined) {
  const listeners = new Set<() => void>()
  let viewportOpen = false
  const viewport = win?.visualViewport ?? undefined
  const keyboard = win?.navigator.virtualKeyboard
  let previous = viewport ? viewportSnapshot(viewport) : undefined

  const getSnapshot = () => {
    if (keyboard && (keyboard.overlaysContent || keyboard.boundingRect.height > 0)) {
      return keyboard.boundingRect.height > 0
    }

    return viewportOpen
  }

  // iOS Safari can leave dvh at the layout height when the keyboard opens. Follow Discourse's
  // d-virtual-height and use the visual viewport height at normal zoom.
  const getVisibleHeight = () => {
    if (!viewport || viewport.scale !== 1 || !getSnapshot()) return undefined
    return Math.round(viewport.height)
  }

  const notify = () => {
    for (const listener of listeners) listener()
  }

  const onViewportResize = () => {
    if (!viewport || !win) return
    const current = viewportSnapshot(viewport)
    const scaledHeightDifference = previous ? (previous.height - current.height) * current.scale : 0
    if (Math.abs(current.height - win.innerHeight / current.scale) <= 1) {
      viewportOpen = false
    } else if (
      !viewportOpen &&
      previous?.width === current.width &&
      scaledHeightDifference > KEYBOARD_THRESHOLD
    ) {
      viewportOpen = true
    } else if (
      !viewportOpen &&
      win.innerHeight - current.height * current.scale > KEYBOARD_THRESHOLD
    ) {
      viewportOpen = true
    }
    previous = current
    notify()
  }

  const subscribe = (listener: () => void) => {
    if (!win) return () => {}
    if (listeners.size === 0) {
      if (viewport) {
        previous = viewportSnapshot(viewport)
        viewportOpen = win.innerHeight - previous.height * previous.scale > KEYBOARD_THRESHOLD
        viewport.addEventListener("resize", onViewportResize)
      }
      keyboard?.addEventListener("geometrychange", notify)
    }
    listeners.add(listener)

    return () => {
      listeners.delete(listener)
      if (listeners.size === 0) {
        viewport?.removeEventListener("resize", onViewportResize)
        keyboard?.removeEventListener("geometrychange", notify)
      }
    }
  }

  return { getSnapshot, getVisibleHeight, subscribe }
}

const store = createSoftwareKeyboardStore(typeof window === "undefined" ? undefined : window)

function getServerSnapshot() {
  return false
}

export function useSoftwareKeyboardOpen(): boolean {
  return useSyncExternalStore(store.subscribe, store.getSnapshot, getServerSnapshot)
}

export function useKeyboardVisibleHeight(): number | undefined {
  return useSyncExternalStore(store.subscribe, store.getVisibleHeight, () => undefined)
}
