import { useForm } from "@tanstack/react-form"
import { Check, CircleAlert, Copy, WandSparkles } from "lucide-react"
import { useEffect, useState } from "react"
import { StickToBottom, useStickToBottomContext } from "use-stick-to-bottom"
import { z } from "zod"

import type { MeetingAnswer } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { ScrollToBottomButton } from "@/components/scroll-to-bottom-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Bubble, BubbleContent } from "@/components/ui/bubble"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { toast } from "@/components/ui/toast"
import { copyText } from "@/features/browser/copy-text"
import Markdown from "@/features/chat/markdown"

import { maxPrepNote } from "./meetings-state"
import { useSetPrepNote, type useMeetingAnswers } from "./use-meeting-answers"

// The suggestions beside a meeting being recorded (issue #3006), following Project Raven's overlay
// (https://github.com/Laxcorp-Research/project-raven, src/renderer/src/components/overlay/OverlayWindow.tsx at
// 9e8869c957a04bd1f09563863fc27eadd21e3371, MIT, Copyright (c) 2026 Laxcorp Software Design - FZCO): the thread with
// what was pressed on the right and its answer under it, two dots until the first words, an error in the thread, Copy
// under a whole answer, the end followed while the reader is there with an arrow back to it, and the button under the
// thread, off while an answer is written. Trying again is pressing it again.

const label = "What should I say?"

export function Suggestions({
  meetingId,
  prepNote,
  feed,
}: {
  meetingId: string
  prepNote: string
  feed: ReturnType<typeof useMeetingAnswers>
}) {
  const { answers, ready, ask } = feed
  const busy = ask.isPending || answers.at(-1)?.state === "writing"

  return (
    <div className="flex flex-col gap-3">
      <section aria-label="Suggestions" className="flex flex-col rounded-xl border bg-card">
        <StickToBottom className="relative flex h-80 flex-col" resize="instant" initial="instant">
          <StickToBottom.Content
            role="log"
            aria-label="Suggestions so far"
            className="flex min-h-full flex-col gap-4 p-3"
          >
            {ready && answers.length === 0 && (
              <p className="m-auto max-w-64 text-center text-sm text-muted-foreground">
                Press the button for words you can say next. They follow your prep note.
              </p>
            )}
            {answers.map((a) => (
              <Entry key={a.id} answer={a} />
            ))}
          </StickToBottom.Content>
          <ToTheEnd pressed={answers.at(-1)?.id} />
        </StickToBottom>
        <div className="flex flex-col gap-2 border-t p-2">
          <ErrorAlert error={ask.error} />
          <Button
            disabled={busy}
            onClick={() =>
              ask.mutate({
                path: { meeting_id: meetingId },
                body: { action: "what_should_i_say" },
              })
            }
          >
            <WandSparkles data-icon="inline-start" />
            {label}
          </Button>
        </div>
      </section>
      <PrepNote meetingId={meetingId} note={prepNote} />
    </div>
  )
}

// ToTheEnd brings the reader to a new request (Raven's beginAiRequest scrolls there), and back when they scrolled up.
function ToTheEnd({ pressed }: { pressed?: string }) {
  const { isAtBottom, scrollToBottom } = useStickToBottomContext()

  useEffect(() => {
    void scrollToBottom("instant")
  }, [pressed, scrollToBottom])

  if (isAtBottom) return null

  return (
    <ScrollToBottomButton label="Go to the last suggestion" onClick={() => void scrollToBottom()} />
  )
}

function Entry({ answer }: { answer: MeetingAnswer }) {
  return (
    <article data-testid="suggestion" className="flex flex-col gap-2">
      <Bubble variant="tinted" align="end">
        <BubbleContent>{label}</BubbleContent>
      </Bubble>
      {answer.text && <Markdown text={answer.text} streaming={answer.state === "writing"} />}
      {answer.state === "writing" && !answer.text && (
        <output className="flex items-center gap-1.5 py-2 text-muted-foreground">
          <span className="size-1.5 animate-pulse rounded-full bg-current" aria-hidden />
          <span className="size-1.5 animate-pulse rounded-full bg-current" aria-hidden />
          <span className="sr-only">Writing…</span>
        </output>
      )}
      {answer.state === "done" && <CopyAnswer text={answer.text} />}
      {(answer.state === "failed" || answer.state === "cut_short") && (
        <Alert variant="destructive">
          <CircleAlert />
          <AlertTitle>
            {answer.state === "failed" ? "No suggestion" : "This suggestion is not whole"}
          </AlertTitle>
          <AlertDescription>{answer.failure}</AlertDescription>
        </Alert>
      )}
    </article>
  )
}

function CopyAnswer({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    if (!copied) return
    const timer = setTimeout(() => setCopied(false), 1500)

    return () => clearTimeout(timer)
  }, [copied])

  return (
    <div className="flex">
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={copied ? "Copied" : "Copy"}
        onClick={() => void copyText(text).then((result) => setCopied(result === "copied"))}
      >
        {copied ? <Check /> : <Copy />}
      </Button>
    </div>
  )
}

const schema = z.object({
  note: z.string().max(maxPrepNote, `At most ${maxPrepNote.toLocaleString("en")} characters.`),
})

// PrepNote is the owner's brief, which the next suggestion follows (Raven's mode text).
function PrepNote({ meetingId, note }: { meetingId: string; note: string }) {
  const save = useSetPrepNote(meetingId)
  const form = useForm({
    defaultValues: { note },
    validators: { onSubmit: schema },
    onSubmit: async ({ value, formApi }) => {
      const kept = await save.mutateAsync({
        path: { meeting_id: meetingId },
        body: { prep_note: value.note },
      })
      formApi.reset({ note: kept.prep_note })
      toast.add({ title: "Prep note saved", type: "success" })
    },
  })

  return (
    <div className="rounded-xl border bg-card p-3">
      <form
        noValidate
        className="flex flex-col gap-2"
        onSubmit={(e) => {
          e.preventDefault()
          // What was refused is shown by ErrorAlert.
          void form.handleSubmit().catch(() => undefined)
        }}
      >
        <form.Field name="note">
          {(field) => (
            <Field data-invalid={!field.state.meta.isValid || undefined}>
              <FieldLabel htmlFor="prep-note">Prep note</FieldLabel>
              <Textarea
                id="prep-note"
                rows={3}
                value={field.state.value}
                aria-invalid={!field.state.meta.isValid || undefined}
                placeholder="We can ship on the 14th. Do not promise a discount."
                onChange={(e) => field.handleChange(e.target.value)}
              />
              <FieldDescription>
                What to say, what to avoid, answers you prepared. The next suggestion follows it.
              </FieldDescription>
              <FieldError errors={field.state.meta.errors} />
            </Field>
          )}
        </form.Field>
        <ErrorAlert error={save.error} />
        <form.Subscribe selector={(s) => [s.isSubmitting, s.isDefaultValue] as const}>
          {([submitting, same]) => (
            <div className="flex justify-end">
              <Button type="submit" variant="outline" size="sm" disabled={submitting || same}>
                {submitting && <Spinner data-icon="inline-start" />}
                Save
              </Button>
            </div>
          )}
        </form.Subscribe>
      </form>
    </div>
  )
}
