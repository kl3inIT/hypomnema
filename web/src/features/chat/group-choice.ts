import { createContext, useContext, useState } from "react"

// The owner's choices to open or close the groups of pi's work and the quiet lines, kept by their members (chat-state.ts
// membersOf; issues #2453, #2675): these stay the same whichever of the tools pi ran in parallel finishes first, and
// whatever an older page or a live turn adds. Conversation holds the choices, so one also outlives a row the
// virtualized list unmounts.
export type GroupChoices = {
  choices: Record<string, boolean>
  choose: (members: string[], open: boolean) => void
}

export const GroupChoicesContext = createContext<GroupChoices | null>(null)

// chooseFor records the choice for every member of the group.
export function chooseFor(choices: Record<string, boolean>, members: string[], open: boolean) {
  return { ...choices, ...Object.fromEntries(members.map((m) => [m, open])) }
}

// choiceOf is the choice for the group of these members, null until the owner makes one. Of two groups that joined, one
// they opened keeps the whole open.
export function choiceOf(choices: Record<string, boolean>, members: string[]): boolean | null {
  const kept = members.filter((m) => m in choices)

  return kept.length > 0 ? kept.some((m) => choices[m]) : null
}

// useGroupChoice is the owner's choice for the group of these members. A group of live thoughts alone, whose keys the
// next message's thoughts take, or one drawn outside a Conversation, has it in its own state.
export function useGroupChoice(members: string[]): [boolean | null, (open: boolean) => void] {
  const store = useContext(GroupChoicesContext)
  const [own, setOwn] = useState<boolean | null>(null)
  const stable = members.filter((m) => !m.startsWith("live-"))
  const choose = (open: boolean) => {
    setOwn(open)
    store?.choose(stable, open)
  }

  return [(store && choiceOf(store.choices, stable)) ?? own, choose]
}
