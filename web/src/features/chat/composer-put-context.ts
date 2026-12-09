import { createContext, useContext } from "react"

// ComposerPutContext lets a row of the chat put a text in the chat's composer for the owner to read and send (issue
// #2454, "Forward to the main chat"). Outside a chat that has a composer it is null, and the row offers no button.
export type ComposerPut = (text: string) => void

export const ComposerPutContext = createContext<ComposerPut | null>(null)

export function useComposerPut() {
  return useContext(ComposerPutContext)
}
