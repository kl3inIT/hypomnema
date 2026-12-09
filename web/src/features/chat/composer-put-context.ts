import { createContext, useContext, useState } from "react"

// ComposerPutContext lets a row of the chat put a text in the chat's composer for the owner to read and send (issue
// #2454, "Forward to the main chat"). Outside a chat that has a composer it is null, and the row offers no button.
// whenDrafted: when the draft already has `has`, `use` is put instead of the text (the forward of an answer leaves the
// question out only while it is still in the draft).
export type WhenDrafted = { has: string; use: string }
export type ComposerPut = (text: string, whenDrafted?: WhenDrafted) => void

export const ComposerPutContext = createContext<ComposerPut | null>(null)

export function useComposerPut() {
  return useContext(ComposerPutContext)
}

// ForwardedAsksContext keeps, at the chat's level, what of each ask was forwarded, so the mark survives the list
// unmounting the row; without it (a chat with no composer, a test) the row keeps its own.
export type ForwardedAsks = {
  forwarded: Record<string, string>
  remember: (id: string, what: string) => void
}

export const ForwardedAsksContext = createContext<ForwardedAsks | null>(null)

export function useForwarded(id: string): [string | undefined, (what: string) => void] {
  const chat = useContext(ForwardedAsksContext)
  const [own, setOwn] = useState<string>()

  return chat ? [chat.forwarded[id], (what) => chat.remember(id, what)] : [own, setOwn]
}
