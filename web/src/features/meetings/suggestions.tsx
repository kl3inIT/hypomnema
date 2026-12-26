import {
  ArrowUp,
  Camera,
  Check,
  ChevronRight,
  CircleAlert,
  Copy,
  MessageSquareText,
  RotateCcw,
  Sparkles,
  WandSparkles,
} from "lucide-react"
import { useEffect, useState, type Dispatch, type ReactNode, type SetStateAction } from "react"
import { StickToBottom, useStickToBottomContext } from "use-stick-to-bottom"

import type { MeetingAnswer } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { ScrollToBottomButton } from "@/components/scroll-to-bottom-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Bubble, BubbleContent } from "@/components/ui/bubble"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { copyText } from "@/features/browser/copy-text"
import Markdown from "@/features/chat/markdown"

import { AnswerSources } from "./answer-sources"
import { cutQuestion, prepNoteSchema, pressed } from "./meetings-state"
import type { useLeftOut, useMeetingAnswers, usePrepNote } from "./use-meeting-answers"

// The thread beside a meeting being recorded (issue #3006), following Project Raven's overlay
// (https://github.com/Laxcorp-Research/project-raven, src/renderer/src/components/overlay/OverlayWindow.tsx at
// 9e8869c957a04bd1f09563863fc27eadd21e3371, MIT, Copyright (c) 2026 Laxcorp Software Design - FZCO): what was pressed or
// typed on the right and its answer under it, whether a picture was sent, with its preview, two dots until the first
// words, an error in the thread, Copy and Tell me more under a whole answer, the end followed while the reader is there
// with an arrow back to it, and under the thread the buttons and the field, off while an answer is written. Trying
// again is pressing it again.

type Feed = ReturnType<typeof useMeetingAnswers>

const buttons = [
  { action: "assist", label: "Assist", icon: Sparkles },
  { action: "what_should_i_say", label: "What should I say?", icon: WandSparkles },
  { action: "follow_up", label: "Follow-up questions", icon: MessageSquareText },
  { action: "recap", label: "Recap", icon: RotateCcw },
] as const

export function Suggestions({
  prepNote,
  leftOut,
  feed,
  question,
  setQuestion,
  seesTab,
}: {
  prepNote: ReturnType<typeof usePrepNote>
  leftOut: ReturnType<typeof useLeftOut>
  feed: Feed
  // question is what is typed, held by the page as the prep note is.
  question: string
  setQuestion: Dispatch<SetStateAction<string>>
  // seesTab: this page records the meeting with the shared tab's picture.
  seesTab: boolean
}) {
  const { answers, ready, previews, ask } = feed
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
                Press a button or ask a question. The answers follow your prep note.
              </p>
            )}
            {answers.map((a) => (
              <Entry
                key={a.id}
                answer={a}
                preview={previews[a.id]}
                more={
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={busy}
                    onClick={() => ask.mutate({ action: "tell_me_more" })}
                  >
                    <ChevronRight data-icon="inline-start" />
                    Tell me more
                  </Button>
                }
              />
            ))}
          </StickToBottom.Content>
          <ToTheEnd pressed={answers.at(-1)?.id} />
        </StickToBottom>
        <div className="flex flex-col gap-2 border-t p-2">
          <ErrorAlert error={ask.error} />
          <div className="flex flex-wrap gap-1.5">
            {buttons.map(({ action, label, icon: Icon }) => (
              <Button
                key={action}
                variant="outline"
                size="sm"
                disabled={busy}
                onClick={() => ask.mutate({ action })}
              >
                <Icon data-icon="inline-start" />
                {label}
              </Button>
            ))}
          </div>
          <AskField
            ask={ask}
            busy={busy}
            question={question}
            setQuestion={setQuestion}
            seesTab={seesTab}
          />
        </div>
      </section>
      <PrepNote {...prepNote} />
      <div className="rounded-lg bg-card">
        <AnswerSources value={leftOut.value} onChange={leftOut.change} during />
      </div>
      <ErrorAlert error={leftOut.error} />
    </div>
  )
}

// AskField is Raven's input row: Enter sends, Ctrl or Cmd with Enter is Assist, an empty field sends nothing, and the
// field is emptied as it is sent. The words come back when they were not asked, unless others were typed meanwhile.
function AskField({
  ask,
  busy,
  question,
  setQuestion,
  seesTab,
}: {
  ask: Feed["ask"]
  busy: boolean
  question: string
  setQuestion: Dispatch<SetStateAction<string>>
  seesTab: boolean
}) {
  function send() {
    const typed = question.trim()
    if (busy || !typed) return
    const back = () => setQuestion((now) => now || question)
    setQuestion("")
    ask.mutate(
      { action: "question", question: typed },
      { onError: back, onSuccess: ({ started }) => !started && back() },
    )
  }

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault()
        send()
      }}
    >
      <InputGroup>
        <InputGroupInput
          aria-label="Ask a question"
          aria-keyshortcuts="Control+Enter Meta+Enter"
          placeholder={
            seesTab ? "Ask about your screen or conversation" : "Ask about the conversation"
          }
          autoComplete="off"
          value={question}
          onChange={(e) => setQuestion(cutQuestion(e.target.value))}
          onKeyDown={(e) => {
            if (e.key !== "Enter") return
            // Enter that ends an input method's word is not the owner's.
            if (e.nativeEvent.isComposing || e.shiftKey) {
              e.preventDefault()
            } else if (e.metaKey || e.ctrlKey) {
              e.preventDefault()
              if (!busy) ask.mutate({ action: "assist" })
            }
          }}
        />
        <InputGroupAddon align="inline-end">
          <InputGroupButton
            type="submit"
            size="icon-xs"
            variant="default"
            aria-label="Send"
            disabled={busy || !question.trim()}
          >
            <ArrowUp />
          </InputGroupButton>
        </InputGroupAddon>
      </InputGroup>
    </form>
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

function Entry({
  answer,
  preview,
  more,
}: {
  answer: MeetingAnswer
  preview?: string
  more: ReactNode
}) {
  return (
    <article data-testid="suggestion" className="flex flex-col gap-2">
      <Bubble variant="tinted" align="end">
        <BubbleContent>{pressed(answer)}</BubbleContent>
      </Bubble>
      {answer.picture && <Sent preview={preview} />}
      {answer.text && <Markdown text={answer.text} streaming={answer.state === "writing"} />}
      {answer.state === "writing" && !answer.text && (
        <output className="flex items-center gap-1.5 py-2 text-muted-foreground">
          <span className="size-1.5 animate-pulse rounded-full bg-current" aria-hidden />
          <span className="size-1.5 animate-pulse rounded-full bg-current" aria-hidden />
          <span className="sr-only">Writing…</span>
        </output>
      )}
      {answer.state === "done" && (
        <div className="flex items-center gap-1">
          <CopyAnswer text={answer.text} />
          {more}
        </div>
      )}
      {(answer.state === "failed" || answer.state === "cut_short") && (
        <Alert variant="destructive">
          <CircleAlert />
          <AlertTitle>
            {answer.state === "failed" ? "No answer" : "This answer is not whole"}
          </AlertTitle>
          <AlertDescription>{answer.failure}</AlertDescription>
        </Alert>
      )}
    </article>
  )
}

// Sent says a picture went with it. The page that pressed shows it small, on hover, focus or a tap; another page, or
// this one loaded again, has only the words, as the picture is kept nowhere.
function Sent({ preview }: { preview?: string }) {
  const words = (
    <>
      Sent with a picture of the tab
      <Camera data-icon="inline-end" aria-hidden />
    </>
  )

  if (!preview) {
    return (
      <p className="flex items-center justify-end gap-1 text-xs text-muted-foreground [&_svg]:size-3.5">
        {words}
      </p>
    )
  }

  return (
    <div className="flex justify-end">
      <Popover>
        <PopoverTrigger openOnHover render={<Button variant="ghost" size="xs" />}>
          {words}
        </PopoverTrigger>
        <PopoverContent align="end">
          <img src={preview} alt="The tab as it was sent" className="w-full rounded-md" />
        </PopoverContent>
      </Popover>
    </div>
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
    <Button
      variant="ghost"
      size="icon-sm"
      aria-label={copied ? "Copied" : "Copy"}
      onClick={() => void copyText(text).then((result) => setCopied(result === "copied"))}
    >
      {copied ? <Check /> : <Copy />}
    </Button>
  )
}

// PrepNote is the owner's brief, which the next suggestion follows (Raven's mode text).
function PrepNote({ form, error }: ReturnType<typeof usePrepNote>) {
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
        <form.Field name="text" validators={{ onSubmit: prepNoteSchema }}>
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
              {/* Save is beside the words, not under them: at the end of the page its toast would cover it. */}
              <div className="flex items-start justify-between gap-3">
                <FieldDescription>
                  What to say, what to avoid, answers you prepared. The next answer follows it.
                </FieldDescription>
                <form.Subscribe selector={(s) => [s.isSubmitting, s.isDefaultValue] as const}>
                  {([submitting, same]) => (
                    <Button type="submit" variant="outline" size="sm" disabled={submitting || same}>
                      {submitting && <Spinner data-icon="inline-start" />}
                      Save
                    </Button>
                  )}
                </form.Subscribe>
              </div>
              <FieldError errors={field.state.meta.errors} />
            </Field>
          )}
        </form.Field>
        <ErrorAlert error={error} />
      </form>
    </div>
  )
}
