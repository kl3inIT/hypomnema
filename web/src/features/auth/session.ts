import { useSyncExternalStore } from "react"

import { client } from "@/api/generated/client.gen"
import { createSession, deleteSession, getMe } from "@/api/generated/sdk.gen"

// Whether this browser is signed in. The session is an HttpOnly cookie the server sets (issue #114, as Omnigent's):
// the page cannot read it, so it asks the server who it is, and holds nothing in storage.

export type SessionState = "checking" | "signed-in" | "signed-out"

const listeners = new Set<() => void>()
let state: SessionState = "checking"
let version = 0
// Incremented on sign-in, sign-out and reset so an in-flight request or checkSession started before
// the transition cannot overwrite the new state when it settles later.
let epoch = 0
const requestEpoch = new WeakMap<Request, number>()

function set(next: SessionState) {
  if (state === next) return

  if (next === "signed-in") version += 1
  state = next
  for (const notify of listeners) notify()
}

function subscribe(notify: () => void) {
  listeners.add(notify)

  return () => listeners.delete(notify)
}

export function useSession(): SessionState {
  return useSyncExternalStore(
    subscribe,
    () => state,
    () => "checking" as const,
  )
}

// Account preferences cached in this page belong to one sign-in, even after another user signs in here.
export function useSessionVersion() {
  return useSyncExternalStore(subscribe, () => version)
}

// A request the server refuses for want of a session ends the one this page thought it had: it ran out, or a new
// password ended it. A 401 from a request started before a newer sign-in is ignored.
client.interceptors.request.use((request) => {
  requestEpoch.set(request, epoch)

  return request
})

client.interceptors.response.use((response, request) => {
  if (response.status === 401 && requestEpoch.get(request) === epoch) set("signed-out")

  return response
})

// Asks the server whether the cookie this browser has, if any, is a session.
export async function checkSession() {
  const started = epoch
  try {
    await getMe()
    if (started === epoch) set("signed-in")
  } catch {
    if (started === epoch) set("signed-out")
  }
}

// What the server says when it refuses a sign-in: a wrong name or password, or too many wrong tries.
export class SignInError extends Error {}

export async function signIn(username: string, password: string) {
  try {
    await createSession({ body: { username, password } })
  } catch (error) {
    const refused = error as { code?: string; message?: string } | undefined
    throw new SignInError(
      refused?.code === "rate_limited" && refused.message
        ? `${refused.message[0]?.toUpperCase()}${refused.message.slice(1)}.`
        : "The name or the password is wrong.",
    )
  }

  epoch += 1
  set("signed-in")
}

export async function signOut() {
  epoch += 1
  try {
    await deleteSession()
  } catch {
    // The page shows the sign-in screen either way.
  }

  set("signed-out")
}

// For tests: a page starts not knowing.
export function resetSession() {
  epoch += 1
  set("checking")
}
