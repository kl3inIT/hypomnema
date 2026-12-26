import { useQuery } from "@tanstack/react-query"
import { ChevronDown } from "lucide-react"
import { useId } from "react"

import "@/api/client"
import { listMeetingSourcesOptions } from "@/api/generated/@tanstack/react-query.gen"
import type { MeetingLeftOut } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"

import { leftOutText, withName } from "./meetings-state"

type Change = (next: MeetingLeftOut) => void

// AnswerSources is what a meeting's suggestions read besides the call (issue #3006): the memory about the owner, their
// notes and their past meetings, each kind with a switch and each note and meeting with a box, all in until the owner
// leaves one out. It is folded in the start dialog and under the prep note, and reads the names only once unfolded,
// so nothing waits for them; without them the switches still work.
export function AnswerSources({
  value,
  onChange,
  during = false,
}: {
  value: MeetingLeftOut
  onChange: Change
  // during says a meeting is being recorded, so that earlier answers may have used a source left out now.
  during?: boolean
}) {
  return (
    <Collapsible>
      <div className="rounded-lg border p-1">
        <div className="flex items-center justify-between gap-2 pe-2">
          <CollapsibleTrigger render={<Button type="button" variant="ghost" size="sm" />}>
            <ChevronDown
              className="transition-transform [[data-panel-open]_&]:rotate-180"
              aria-hidden
            />
            What suggestions read
          </CollapsibleTrigger>
          <span className="text-xs text-muted-foreground">{leftOutText(value)}</span>
        </div>
        <CollapsibleContent>
          <div className="flex flex-col gap-3 px-2 pt-2 pb-2">
            {during && (
              <p className="text-sm text-muted-foreground">
                Leaving out a source does not take back earlier answers that used it: they are still
                sent with your next questions.
              </p>
            )}
            <Kinds value={value} onChange={onChange} />
          </div>
        </CollapsibleContent>
      </div>
    </Collapsible>
  )
}

function Kinds({ value, onChange }: { value: MeetingLeftOut; onChange: Change }) {
  const sources = useQuery(listMeetingSourcesOptions())
  const notes = sources.data?.notes.map((n) => ({ name: n.path, label: n.path }))
  const meetings = sources.data?.meetings.map((m) => ({
    name: m.id,
    label: m.title,
    day: new Date(m.created_at).toLocaleDateString(undefined, { dateStyle: "medium" }),
  }))

  return (
    <FieldGroup>
      <Kind
        label="What Hypomnema remembers about you"
        reads={!value.memory}
        onReads={(reads) => onChange({ ...value, memory: !reads })}
      />
      <Kind
        label="Notes"
        description="Your main Bot's. The parts that fit the moment."
        reads={!value.all_notes}
        onReads={(reads) => onChange({ ...value, all_notes: !reads })}
        items={notes}
        none="No notes yet."
        out={value.notes}
        onOut={(out) => onChange({ ...value, notes: out })}
      />
      <Kind
        label="Past meetings"
        description="The parts of their notes and transcripts that fit the moment."
        reads={!value.all_meetings}
        onReads={(reads) => onChange({ ...value, all_meetings: !reads })}
        items={meetings}
        none="No past meetings yet."
        out={value.meetings}
        onOut={(out) => onChange({ ...value, meetings: out })}
      />
      {sources.isPending && (
        <output className="flex items-center gap-2 text-sm text-muted-foreground">
          <Spinner aria-hidden />
          Reading the names…
        </output>
      )}
      <ErrorAlert error={sources.error} />
    </FieldGroup>
  )
}

type Item = { name: string; label: string; day?: string }

function Kind({
  label,
  description,
  reads,
  onReads,
  items,
  none,
  out = [],
  onOut,
}: {
  label: string
  description?: string
  reads: boolean
  onReads: (reads: boolean) => void
  // items are the kind's names; undefined for a kind without any, or not read yet.
  items?: Item[]
  none?: string
  out?: string[]
  onOut?: (out: string[]) => void
}) {
  const id = useId()

  return (
    <div className="flex flex-col gap-2">
      <Field orientation="horizontal">
        <Switch id={id} checked={reads} onCheckedChange={onReads} />
        <FieldContent>
          <FieldLabel htmlFor={id}>{label}</FieldLabel>
          {description && <FieldDescription>{description}</FieldDescription>}
        </FieldContent>
      </Field>
      {reads && items && items.length === 0 && (
        <p className="ps-11 text-sm text-muted-foreground">{none}</p>
      )}
      {reads && items && items.length > 0 && (
        <ul
          aria-label={label}
          className="flex max-h-44 flex-col gap-2 overflow-y-auto overscroll-contain rounded-md border p-2"
        >
          {items.map((item) => (
            <li key={item.name}>
              <Field orientation="horizontal">
                <Checkbox
                  id={`${id}-${item.name}`}
                  checked={!out.includes(item.name)}
                  onCheckedChange={(checked) => onOut?.(withName(out, item.name, !checked))}
                />
                <div className="flex min-w-0 flex-1 items-center gap-2">
                  <div className="min-w-0 flex-1">
                    <FieldLabel htmlFor={`${id}-${item.name}`}>
                      <span className="font-normal wrap-anywhere">{item.label}</span>
                    </FieldLabel>
                  </div>
                  {item.day && (
                    <span className="shrink-0 text-xs text-muted-foreground">{item.day}</span>
                  )}
                </div>
              </Field>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
