import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"

import "@/api/client"
import {
  getMeetingQueryKey,
  setMeetingLeftOutMutation,
  setMeetingPrepNoteMutation,
} from "@/api/generated/@tanstack/react-query.gen"
import { askMeeting, streamMeetingAnswers } from "@/api/generated/sdk.gen"
import type {
  MeetingAnswer,
  MeetingAsk,
  MeetingDetail,
  MeetingLeftOut,
} from "@/api/generated/types.gen"
import { toast } from "@/components/ui/toast"
import { checkSession } from "@/features/auth/session"
import { createReconnectBackoff, isAuthFailure, waitForReconnect } from "@/lib/reconnect-backoff"

import { takePicture } from "./meeting-picture"
import { nothingLeftOut, putAnswer } from "./meetings-state"
import { useSavedText } from "./use-saved-text"

// useMeetingAnswers follows what the owner asked in a meeting being recorded (issue #3006) from GET
// /meetings/{id}/answers/stream, the way useChatStream follows a chat: each frame is an answer with its whole text so
// far, all of them when the stream opens, so one opened again after a drop or a reload misses nothing. picture is the shared
// tab's, of a meeting recorded in this page: one frame of it goes with Assist and a typed question (Raven's
// handleAssist and handleSend), and its preview stays in this page.
// pressed is called at a press; what it returns settles once what the owner left out by then, and since, is kept, and
// fails when some of it was not: the press then asks nothing.
export function useMeetingAnswers(
  id: string,
  picture: () => MediaStreamTrack | undefined,
  pressed: () => () => Promise<void>,
) {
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
      const saved = pressed()
      const taken =
        asked.action === "assist" || asked.action === "question"
          ? await takePicture(picture())
          : undefined
      await saved()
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

// useLeftOut is what a meeting's suggestions may not read, kept as each box is changed: one save after another, and
// what was chosen last shows meanwhile. One that fails is told, and the boxes show what is kept; so does one made from a
// choice that another page, or a failed save before it, left not kept.
export function useLeftOut(id: string, kept: MeetingLeftOut = nothingLeftOut) {
  const queryClient = useQueryClient()
  const queryKey = getMeetingQueryKey({ path: { meeting_id: id } })
  const [chosen, setChosen] = useState<MeetingLeftOut>()
  const saving = useRef<Promise<unknown>>(Promise.resolve())
  // failed counts the saves that failed, and shown those of them the boxes no longer show as chosen.
  const failed = useRef({ count: 0, shown: 0, error: undefined as unknown })
  const set = useMutation({ ...setMeetingLeftOutMutation(), scope: { id: `left-out-${id}` } })

  function change(next: MeetingLeftOut) {
    setChosen(next)

    const save = set.mutateAsync({
      path: { meeting_id: id },
      body: { left_out: next, was: chosen ?? kept },
    })
    saving.current = save

    const settled = async () => {
      await queryClient.invalidateQueries({ queryKey })
      if (saving.current !== save) return
      saving.current = Promise.resolve()
      setChosen(undefined)
      failed.current.shown = failed.current.count
    }
    void save.then(
      (now) => {
        queryClient.setQueryData<MeetingDetail>(queryKey, (d) => (d ? { ...d, left_out: now } : d))

        return settled()
      },
      (error: unknown) => {
        failed.current.count++
        failed.current.error = error

        return settled()
      },
    )
  }

  function pressed() {
    const { shown } = failed.current

    return async () => {
      let last: Promise<unknown> | undefined
      while (last !== saving.current) {
        last = saving.current
        await last
      }
      if (failed.current.count > shown) throw failed.current.error
    }
  }

  return { value: chosen ?? kept, change, error: set.error, pressed }
}
