import { useLayoutEffect, useRef, useState } from "react"

// Whether a clamped or truncated element really cuts its text, so a toggle is offered only then. It measures while
// collapsed and keeps its last answer while open, since the open element no longer overflows. It measures again when
// the web fonts load: a clamped box keeps its size when the text in it grows, so no resize reports it.
export function useOverflow<T extends HTMLElement>(open: boolean) {
  const ref = useRef<T>(null)
  const [overflows, setOverflows] = useState(false)

  useLayoutEffect(() => {
    const el = ref.current
    if (!el || open) return
    const measure = () =>
      setOverflows(el.scrollHeight > el.clientHeight + 1 || el.scrollWidth > el.clientWidth + 1)
    measure()
    const fonts = document.fonts
    void fonts?.ready.then(measure)
    fonts?.addEventListener?.("loadingdone", measure)
    if (typeof ResizeObserver === "undefined")
      return () => fonts?.removeEventListener?.("loadingdone", measure)
    const observer = new ResizeObserver(measure)
    observer.observe(el)

    return () => {
      observer.disconnect()
      fonts?.removeEventListener?.("loadingdone", measure)
    }
  }, [open])

  return { ref, overflows }
}
