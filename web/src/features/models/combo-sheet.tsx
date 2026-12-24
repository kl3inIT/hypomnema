import { useForm } from "@tanstack/react-form"
import { ArrowDown, ArrowUp, Plus, Trash2, TriangleAlert } from "lucide-react"
import { useState } from "react"
import { z } from "zod"

import type { GatewayModel, GatewayModelTarget } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { ProviderMark } from "@/components/icons/model-mark"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import {
  Sheet,
  SheetClose,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Spinner } from "@/components/ui/spinner"
import { said } from "@/lib/said"

import { isStale, moveTarget, targetKey, type Catalog, type TargetGroup } from "./combos-state"
import { useCreateGatewayModel, usePutGatewayModel } from "./use-models"

// The form asks that something is filled in and that a new combo's name is free among those listed (issue #2874); the
// server refuses one taken since, as OmniRoute's POST /api/combos and 9router-go's guardNameCollision do (issue #2923).
// The name's rule and the targets' are the server's, said in its words (issue #2868).
const comboSchema = (taken: ReadonlySet<string>) =>
  z.object({
    name: z
      .string()
      .trim()
      .min(1, "Name the combo.")
      .refine((name) => !taken.has(name), {
        error: (issue) => `A combo named ${String(issue.input)} exists. Edit it instead.`,
      }),
    targets: z
      .array(z.object({ provider: z.string(), upstream_model: z.string() }))
      .min(1, "Add a target."),
  })

// ComboSheet makes a combo or edits one's targets: its name, then its targets in the order they are tried, each moved
// up or down or removed, as 9router-go's CreateComboModal.svelte and OmniRoute's combo editor hold them, with a target
// its provider no longer offers marked as on the list (OmniRoute StaleModelBadge.tsx).
export function ComboSheet({
  open,
  onOpenChange,
  editing,
  taken,
  groups,
  catalog,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  editing?: GatewayModel
  // taken are the names of the combos there are.
  taken: ReadonlySet<string>
  groups: TargetGroup[]
  catalog?: Catalog
}) {
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" size="lg">
        {open && (
          <ComboForm
            key={editing?.name ?? "new"}
            editing={editing}
            taken={taken}
            groups={groups}
            catalog={catalog}
            onSaved={() => onOpenChange(false)}
          />
        )}
      </SheetContent>
    </Sheet>
  )
}

function ComboForm({
  editing,
  taken,
  groups,
  catalog,
  onSaved,
}: {
  editing?: GatewayModel
  taken: ReadonlySet<string>
  groups: TargetGroup[]
  catalog?: Catalog
  onSaved: () => void
}) {
  const create = useCreateGatewayModel()
  const replace = usePutGatewayModel()
  const save = editing ? replace : create
  const kinds = new Map(groups.map((g) => [g.provider, g.kind] as const))

  const form = useForm({
    defaultValues: {
      name: editing?.name ?? "",
      targets: (editing?.targets ?? []).map((t) => ({
        provider: t.provider,
        upstream_model: t.upstream_model,
      })),
    },
    validators: { onSubmit: comboSchema(editing ? new Set<string>() : taken) },
    onSubmit: ({ value }) => {
      const name = value.name.trim()
      save.mutate(
        { model: name, targets: value.targets },
        {
          onSuccess: () => {
            said(editing ? `Saved ${name}` : `Made ${name}`)
            onSaved()
          },
        },
      )
    },
  })

  return (
    <form
      className="flex min-h-0 flex-1 flex-col"
      onSubmit={(event) => {
        event.preventDefault()
        void form.handleSubmit()
      }}
    >
      <SheetHeader>
        <SheetTitle>{editing ? `Edit ${editing.name}` : "New combo"}</SheetTitle>
        <SheetDescription>
          One model name served from its targets in order: the next is tried when one is resting or
          refuses before it answers.
        </SheetDescription>
      </SheetHeader>

      <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto px-4 pb-4">
        <ErrorAlert error={save.error} />
        <FieldGroup>
          <form.Field name="name">
            {(field) => {
              const invalid = field.state.meta.isTouched && !field.state.meta.isValid
              return (
                <Field data-invalid={invalid || undefined}>
                  <FieldLabel htmlFor="combo-name">Name</FieldLabel>
                  <Input
                    id="combo-name"
                    name={field.name}
                    value={field.state.value}
                    onBlur={field.handleBlur}
                    onChange={(event) => field.handleChange(event.target.value)}
                    placeholder="deepseek-v4.1-flash"
                    readOnly={editing !== undefined}
                    aria-invalid={invalid || undefined}
                    autoComplete="off"
                    spellCheck={false}
                  />
                  <FieldDescription>
                    {editing
                      ? "What a client and a chain entry call it. To rename it, make a new combo."
                      : "What a client and a chain entry call it, under the model-gateway provider."}
                  </FieldDescription>
                  {invalid && <FieldError errors={field.state.meta.errors} />}
                </Field>
              )
            }}
          </form.Field>

          <form.Field name="targets">
            {(field) => {
              const targets = field.state.value
              const chosen = new Set(targets.map(targetKey))
              const invalid = field.state.meta.isTouched && !field.state.meta.isValid

              return (
                <Field data-invalid={invalid || undefined}>
                  <div className="flex items-center justify-between gap-2">
                    <FieldLabel>Targets</FieldLabel>
                    <TargetPicker
                      groups={groups}
                      chosen={chosen}
                      onPick={(target) => field.handleChange([...targets, target])}
                    />
                  </div>
                  <FieldDescription>Tried from the first.</FieldDescription>
                  {targets.length === 0 ? (
                    <p className="rounded-lg border border-dashed px-3 py-5 text-center text-xs text-muted-foreground">
                      No target yet.
                    </p>
                  ) : (
                    <ol aria-label="Targets" className="flex flex-col gap-2">
                      {targets.map((target, index) => (
                        <TargetRow
                          key={targetKey(target)}
                          target={target}
                          index={index}
                          last={index === targets.length - 1}
                          kind={kinds.get(target.provider) ?? ""}
                          stale={isStale(target, catalog)}
                          onMove={(delta) => field.handleChange(moveTarget(targets, index, delta))}
                          onRemove={() => field.handleChange(targets.filter((_, i) => i !== index))}
                        />
                      ))}
                    </ol>
                  )}
                  {invalid && <FieldError errors={field.state.meta.errors} />}
                </Field>
              )
            }}
          </form.Field>
        </FieldGroup>
      </div>

      <SheetFooter>
        <div className="flex justify-end gap-2">
          <SheetClose render={<Button type="button" variant="outline" />}>Cancel</SheetClose>
          <Button type="submit" disabled={save.isPending}>
            {save.isPending && <Spinner data-icon="inline-start" />}
            {editing ? "Save" : "Make combo"}
          </Button>
        </div>
      </SheetFooter>
    </form>
  )
}

function TargetRow({
  target,
  index,
  last,
  kind,
  stale,
  onMove,
  onRemove,
}: {
  target: GatewayModelTarget
  index: number
  last: boolean
  kind: string
  stale: boolean
  onMove: (delta: -1 | 1) => void
  onRemove: () => void
}) {
  const key = targetKey(target)

  return (
    <li
      data-testid="combo-target-row"
      className="flex items-center gap-2 rounded-lg border bg-card px-3 py-2"
    >
      <span className="w-4 shrink-0 text-xs text-muted-foreground tabular-nums">{index + 1}</span>
      <ProviderMark kind={kind} className="size-4 shrink-0" />
      <span className="flex min-w-0 flex-1 flex-col gap-1">
        <span className="font-mono text-xs font-medium break-all">{key}</span>
        {stale && <StaleBadge provider={target.provider} />}
      </span>
      <span className="flex shrink-0 items-center">
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={`Move ${key} up`}
          disabled={index === 0}
          onClick={() => onMove(-1)}
        >
          <ArrowUp />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={`Move ${key} down`}
          disabled={last}
          onClick={() => onMove(1)}
        >
          <ArrowDown />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={`Remove ${key}`}
          onClick={onRemove}
        >
          <Trash2 />
        </Button>
      </span>
    </li>
  )
}

// StaleBadge marks a target its provider's catalog no longer lists, OmniRoute's StaleModelBadge.tsx.
export function StaleBadge({ provider }: { provider: string }) {
  return (
    <span className="flex">
      <Badge
        variant="warning"
        data-testid="stale-target"
        title={`${provider} no longer offers this model`}
      >
        <TriangleAlert data-icon="inline-start" />
        Not offered
      </Badge>
    </span>
  )
}

// TargetPicker adds a target from the gateway's catalog, grouped by provider, with a search; a target already in the
// combo is not offered again (9router-go CreateComboModal.svelte).
function TargetPicker({
  groups,
  chosen,
  onPick,
}: {
  groups: TargetGroup[]
  chosen: ReadonlySet<string>
  onPick: (target: GatewayModelTarget) => void
}) {
  const [open, setOpen] = useState(false)

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <Button type="button" variant="outline" size="sm">
            <Plus data-icon="inline-start" />
            Add target
          </Button>
        }
      />
      <PopoverContent align="end">
        <Command>
          <CommandInput placeholder="Search models…" aria-label="Search models" />
          <CommandList>
            <CommandEmpty>No model matches.</CommandEmpty>
            {groups.map((group) => (
              <CommandGroup key={group.provider} heading={group.title}>
                {group.options
                  .filter((option) => !chosen.has(option.key))
                  .map((option) => (
                    <CommandItem
                      key={option.key}
                      value={`${option.key} ${option.name} ${group.title}`}
                      onSelect={() => {
                        onPick({ provider: option.provider, upstream_model: option.upstream })
                        setOpen(false)
                      }}
                    >
                      <ProviderMark kind={group.kind} className="size-4 shrink-0" />
                      <span className="flex min-w-0 flex-1 flex-col">
                        <span className="truncate">{option.name}</span>
                        <span className="truncate font-mono text-xs text-muted-foreground">
                          {option.key}
                        </span>
                      </span>
                    </CommandItem>
                  ))}
              </CommandGroup>
            ))}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
