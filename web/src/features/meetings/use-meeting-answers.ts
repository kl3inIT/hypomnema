import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useEffect, useState } from "react"

import "@/api/client"
import {
  getMeetingQueryKey,
  setMeetingPrepNoteMutation,
} from "@/api/generated/@tanstack/react-query.gen"
import { askMeeting, streamMeetingAnswers } from "@/api/generated/sdk.gen"
import type { MeetingAnswer, MeetingAsk, MeetingDetail } from "@/api/generated/types.gen"
import { toast } from "@/components/ui/toast"
import { checkSession } from "@/features/auth/session"
import { createReconnectBackoff, isAuthFailure, waitForReconnect } from "@/lib/reconnect-backoff"

import { takePicture } from "./meeting-picture"
import { putAnswer } from "./meetings-state"
import { useSavedText } from "./use-saved-text"

// useMeetingAnswers follows what the owner asked in a meeting being recorded (issue #3006) from GET
// /meetings/{id}/answers/stream, the way useChatStream follows a chat: each frame is an answer with its whole text so
// far, all of them when the stream opens, so one opened again after a drop or a reload misses nothing. picture is the shared
// tab's, of a meeting recorded in this page: one frame of it goes with Assist and a typed question (Raven's
// handleAssist and handleSend), and its preview stays in this page.
export function useMeetingAnswers(id: string, picture: () => MediaStreamTrack | undefined) {
  const [answers, setAnswers] = useState<MeetingAnswer[]>([])
  const [ready, setReady] = useState(false)
  const [previews, setPreviews] = useState<Record<string, string>>({})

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

  const ask = useMutation({
    mutationFn: async (asked: Pick<MeetingAsk, "action" | "question">) => {
      const taken =
        asked.action === "assist" || asked.action === "question"
          ? await takePicture(picture())
          : undefined
      const { data, response } = await askMeeting({
        path: { meeting_id: id },
        body: { ...asked, ...(taken && { picture: taken.data }) },
        throwOnError: true,
      })

      // Not started: another answer was being written, also one asked in another page, and it is the one told.
      return { answer: data, started: response.status === 201, preview: taken?.preview }
    },
    onSuccess: ({ answer, started, preview }) => {
      // The press's own answer shows at once; what the stream told of it meanwhile is newer and stays.
      setAnswers((all) => (all.some((a) => a.id === answer.id) ? all : putAnswer(all, answer)))
      if (started && preview) setPreviews((all) => ({ ...all, [answer.id]: preview }))
    },
  })

  return { answers, ready, previews, ask }
}

// usePrepNote is the form of a meeting's prep note, held by the page so that a tab or a change of width that takes the
// field away loses nothing typed.
export function usePrepNote(id: string, note: string) {
  const queryClient = useQueryClient()
  const set = useMutation({
    ...setMeetingPrepNoteMutation(),
    onSuccess: (kept) =>
      queryClient.setQueryData<MeetingDetail>(
        getMeetingQueryKey({ path: { meeting_id: id } }),
        (d) => (d ? { ...d, prep_note: kept.prep_note || undefined } : d),
      ),
  })
  const form = useSavedText(note, async (text) => {
    const kept = await set.mutateAsync({ path: { meeting_id: id }, body: { prep_note: text } })
    toast.add({ title: "Prep note saved", type: "success" })

    return kept.prep_note
  })

  return { form, error: set.error }
}
