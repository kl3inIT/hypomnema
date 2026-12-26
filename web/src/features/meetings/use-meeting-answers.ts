import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useCallback, useEffect, useState } from "react"

import "@/api/client"
import {
  askMeetingMutation,
  getMeetingQueryKey,
  setMeetingPrepNoteMutation,
} from "@/api/generated/@tanstack/react-query.gen"
import { streamMeetingAnswers } from "@/api/generated/sdk.gen"
import type { MeetingAnswer, MeetingDetail } from "@/api/generated/types.gen"
import { checkSession } from "@/features/auth/session"
import { createReconnectBackoff, isAuthFailure, waitForReconnect } from "@/lib/reconnect-backoff"

import { putAnswer } from "./meetings-state"

// useMeetingAnswers follows what the owner asked in a meeting being recorded (issue #3006) from GET
// /meetings/{id}/answers/stream, the way useChatStream follows a chat: each frame is an answer with its whole text so
// far, all of them when the stream opens, so one opened again after a drop or a reload misses nothing.
export function useMeetingAnswers(id: string) {
  const [answers, setAnswers] = useState<MeetingAnswer[]>([])
  const [ready, setReady] = useState(false)

  useEffect(() => {
    const controller = new AbortController()
    const backoff = createReconnectBackoff()

    async function follow() {
      while (!controller.signal.aborted) {
        let over = false
        const failed = (error: unknown) => {
          if (controller.signal.aborted) return
          if (isAuthFailure(error)) {
            over = true
            void checkSession()
          }
        }

        try {
          const { stream } = await streamMeetingAnswers({
            path: { meeting_id: id },
            signal: controller.signal,
            sseMaxRetryAttempts: 1,
            onSseError: failed,
            onSseEvent: (e) => {
              backoff.reset()
              if (e.event === "ready") setReady(true)
              if (e.event !== "answer") return
              const answer = e.data as unknown as MeetingAnswer
              setAnswers((all) => putAnswer(all, answer))
            },
          })

          for await (const _ of stream) {
            // Frames are handled in onSseEvent, where their names are known.
          }
        } catch (error) {
          failed(error)
        }

        if (over || controller.signal.aborted) break
        if (!(await waitForReconnect(backoff.nextDelayMs(), controller.signal))) break
      }
    }

    void follow()

    return () => controller.abort()
  }, [id])

  // The press's own answer shows at once; what the stream told of it meanwhile is newer and stays.
  const asked = useCallback(
    (answer: MeetingAnswer) =>
      setAnswers((all) => (all.some((a) => a.id === answer.id) ? all : putAnswer(all, answer))),
    [],
  )
  const ask = useMutation({ ...askMeetingMutation(), onSuccess: asked })

  return { answers, ready, ask }
}

// useSetPrepNote keeps a meeting's prep note.
export function useSetPrepNote(id: string) {
  const queryClient = useQueryClient()

  return useMutation({
    ...setMeetingPrepNoteMutation(),
    onSuccess: (kept) =>
      queryClient.setQueryData<MeetingDetail>(
        getMeetingQueryKey({ path: { meeting_id: id } }),
        (d) => (d ? { ...d, prep_note: kept.prep_note || undefined } : d),
      ),
  })
}
