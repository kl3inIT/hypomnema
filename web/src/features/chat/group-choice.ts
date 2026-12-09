import { createContext, useContext, useState } from "react"

// The owner's choices to open or close the groups of pi's work, kept by the call ids of the tools in each (issue
// #2453). A group's React key turns from `live` into a kept message's seq when its first tool finishes, which mounts
// its Activity anew; its calls stay the same, whichever of the tools pi ran in parallel finishes first. Conversation
// holds them, so a choice also outlives a row the virtualized list unmounts.
export type GroupChoices = {
  choices: Record<string, boolean>
  choose: (calls: string[], open: boolean) => void
}

export const GroupChoicesContext = createContext<GroupChoices | null>(null)

// chooseFor records the choice for every call of the group, so any of its calls gives the latest.
export function chooseFor(choices: Record<string, boolean>, calls: string[], open: boolean) {
  return { ...choices, ...Object.fromEntries(calls.map((call) => [call, open])) }
}

// useGroupChoice is the owner's choice for the group of these calls, null until they make one. A group without calls
// (only thoughts), or one drawn outside a Conversation, keeps it in its own state.
export function useGroupChoice(calls: string[]): [boolean | null, (open: boolean) => void] {
  const store = useContext(GroupChoicesContext)
  const [own, setOwn] = useState<boolean | null>(null)

  if (!store || calls.length === 0) return [own, setOwn]

  const kept = calls.find((call) => call in store.choices)

  return [kept === undefined ? null : store.choices[kept]!, (open) => store.choose(calls, open)]
}
