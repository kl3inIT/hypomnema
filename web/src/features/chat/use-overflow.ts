import { useLayoutEffect, useRef, useState } from "react"

// Whether a clamped or truncated element really cuts its text, so a toggle is offered only then. It measures while
// collapsed and keeps its last answer while open, since the open element no longer overflows. It measures again when
// the web fonts load and when its text changes (a Bot named by its id until the Bots are read): a clamped box keeps
// its size when the text in it grows, so no resize reports it. And when it comes into view: a row of the chat's list
// skips its layout while off screen (content-visibility: auto), so a first measure there finds nothing cut.
export function useOverflow<T extends HTMLElement>(open: boolean) {
  const ref = useRef<T>(null)
  const [overflows, setOverflows] = useState(false)

  useLayoutEffect(() => {
    const el = ref.current
    if (!el || open) return
    let live = true
    const measure = () => {
      if (live)
        setOverflows(el.scrollHeight > el.clientHeight + 1 || el.scrollWidth > el.clientWidth + 1)
    }
    measure()
    const fonts = document.fonts
    void fonts?.ready.then(measure)
    fonts?.addEventListener?.("loadingdone", measure)
    const text = new MutationObserver(measure)
    text.observe(el, { characterData: true, childList: true, subtree: true })
    const size = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure)
    size?.observe(el)
    const seen =
      typeof IntersectionObserver === "undefined" ? undefined : new IntersectionObserver(measure)
    seen?.observe(el)

    return () => {
      live = false
      text.disconnect()
      size?.disconnect()
      seen?.disconnect()
      fonts?.removeEventListener?.("loadingdone", measure)
    }
  }, [open])

  return { ref, overflows }
}
