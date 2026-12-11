import { CheckIcon } from "lucide-react"
import { useId, useRef, useState, type KeyboardEvent } from "react"

import type { GatewayModelEffort, Model } from "@/api/generated/types.gen"
import { Button } from "@/components/ui/button"
import {
  Combobox,
  ComboboxCollection,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxGroup,
  ComboboxInput,
  ComboboxItem,
  ComboboxLabel,
  ComboboxList,
  ComboboxTrigger,
} from "@/components/ui/combobox"
import {
  choices,
  matches,
  modelTitle,
  type Choice,
  type Group,
} from "@/features/agents/model-choices"
import { ModelMark, ProviderMark } from "@/components/icons/model-mark"
import { splitModel } from "@/features/agents/profiles-state"
import { useModels } from "@/features/agents/use-profiles"
import { defaultBotModel } from "@/features/bots/bots-state"
import { useBotName, useBots } from "@/features/bots/use-bots"
import { useGatewayModels } from "@/features/models/use-models"

import {
  keyOf,
  levelLabel,
  levelsOf,
  piModels,
  running,
  withModel,
  type ChatChoice,
} from "./chat-model-state"

// The model and effort of a chat, in one composer footer control left of Send (issue #369, merged in #2612),
// after t3code (MIT, Copyright (c) 2026 T3 Tools Inc., https://github.com/pingdotgg/t3code;
// apps/web/src/components/chat/ComposerControlsBar.tsx, ComposerModelEffort.tsx, ProviderModelPicker.tsx) and
// AI Elements (chatbot.tsx): the trigger shows the model's mark, full name (truncating only as a last resort), and
// the effort word when the model reasons. The popup pairs the searchable model list with an effort column beside it
// on desktop (stacked below on phone); a model without reasoning shows no effort word and no effort column.
export function ChatModelControls({
  bot,
  choice,
  onChange,
  disabled,
}: {
  bot: string
  choice: ChatChoice
  onChange: (next: ChatChoice) => void
  disabled?: boolean
}) {
  const bots = useBots().data
  const models = piModels(useModels().data ?? [])
  const gateway = useGatewayModels().data ?? []
  const own = bots?.find((b) => b.id === bot)
  const botName = useBotName(bot)
  const now = running(choice, own)
  const levels = levelsOf(now, gateway)

  return (
    <ModelEffortPicker
      botName={botName}
      botModel={own?.model ?? ""}
      botEffort={own?.effort ?? ""}
      model={now.model}
      effort={now.effort}
      chosenModel={keyOf(choice)}
      chosenEffort={choice.effort}
      levels={levels}
      models={models}
      disabled={disabled}
      onPickModel={(key) => {
        if (key === "") {
          onChange({ ...choice, provider: "", model: "" })
          return levelsOf({ provider: own?.provider ?? "", model: own?.model ?? "" }, gateway)
        }
        const { provider, name } = splitModel(key, models)
        onChange(withModel(choice, { provider, model: name }, gateway))
        return levelsOf({ provider, model: name }, gateway)
      }}
      onPickEffort={(effort) => onChange({ ...choice, effort })}
    />
  )
}

function ModelEffortPicker({
  botName,
  botModel,
  botEffort,
  model,
  effort,
  chosenModel,
  chosenEffort,
  levels,
  models,
  disabled,
  onPickModel,
  onPickEffort,
}: {
  // botName is the Bot's name, said in the default row; its id only while the Bots load.
  botName: string
  botModel: string
  botEffort: string
  // model and effort are what the chat runs with; chosen* are the chat's own ("" for the Bot's).
  model: string
  effort: string
  chosenModel: string
  chosenEffort: string
  levels: GatewayModelEffort[]
  models: Model[]
  disabled?: boolean
  onPickModel: (key: string) => GatewayModelEffort[]
  onPickEffort: (effort: string) => void
}) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState("")
  const searchInputRef = useRef<HTMLInputElement>(null)
  const effortColumnRef = useRef<HTMLDivElement>(null)
  const keepOpenAfterModelPick = useRef(false)

  const botsLabel = `${botName}'s model: ${modelTitle(models, "", botModel || defaultBotModel)}`
  const groups = choices(models, chosenModel, botsLabel)
  const value = groups.flatMap((g) => g.items).find((c) => c.key === chosenModel) ?? null
  const name = model ? modelTitle(models, "", model) : "Default model"
  const hasEffort = levels.length > 0
  const effortWord = hasEffort ? (effort ? levelLabel(effort) : "Default") : null
  const triggerAriaLabel = effortWord ? `Model: ${name}, Effort: ${effortWord}` : `Model: ${name}`
  const triggerTitle = effortWord ? `${name} · ${effortWord}` : name

  function focusEffortColumn() {
    const column = effortColumnRef.current
    if (!column) return
    const target =
      column.querySelector<HTMLInputElement>("input[data-effort-row]:checked") ??
      column.querySelector<HTMLInputElement>("input[data-effort-row]")
    target?.focus({ preventScroll: true })
    target?.scrollIntoView?.({ block: "nearest" })
  }

  return (
    <Combobox<Choice>
      items={groups}
      value={value}
      onValueChange={(next) => {
        if (!next) return
        const nextLevels = onPickModel(next.key)
        keepOpenAfterModelPick.current = nextLevels.length > 0
        if (nextLevels.length > 0) {
          window.requestAnimationFrame(focusEffortColumn)
        }
      }}
      open={open}
      onOpenChange={(next, details) => {
        if (!next && details.reason === "item-press" && keepOpenAfterModelPick.current) {
          keepOpenAfterModelPick.current = false
          return
        }
        keepOpenAfterModelPick.current = false
        setOpen(next)
      }}
      onOpenChangeComplete={(now) => {
        if (!now) setQuery("")
      }}
      inputValue={query}
      onInputValueChange={setQuery}
      filter={matches}
      itemToStringLabel={(c) => c.name}
      itemToStringValue={(c) => c.key}
      isItemEqualToValue={(a, b) => a.key === b.key}
      autoHighlight
      disabled={disabled}
    >
      <ComboboxTrigger
        aria-label={triggerAriaLabel}
        title={triggerTitle}
        render={<Button type="button" variant="ghost" size="sm" shrink />}
      >
        {model && <ModelMark name={model} className="size-3.5" />}
        <span className="min-w-0 truncate">{name}</span>
        {effortWord && <span className="shrink-0 text-muted-foreground">· {effortWord}</span>}
      </ComboboxTrigger>
      <ComboboxContent side="top" align="end" width={hasEffort ? "split" : "list"}>
        <div className={hasEffort ? "flex flex-col sm:flex-row" : undefined}>
          <div className="flex min-w-0 flex-1 flex-col">
            <ComboboxInput
              ref={searchInputRef}
              showTrigger={false}
              aria-label="Search models"
              placeholder="Search models or providers…"
            />
            <ComboboxEmpty>No models found.</ComboboxEmpty>
            <div className={hasEffort ? "flex max-h-44 min-h-0 flex-col sm:max-h-none" : undefined}>
              <ComboboxList>
                {(group: Group) => (
                  <ComboboxGroup key={group.value} items={group.items}>
                    {group.value && (
                      <ComboboxLabel>
                        <span className="flex items-center gap-1.5">
                          <ProviderMark kind={group.kind} className="size-3 opacity-70" />
                          {group.value}
                        </span>
                      </ComboboxLabel>
                    )}
                    <ComboboxCollection>
                      {(c: Choice) => (
                        <ComboboxItem key={c.key} value={c}>
                          <ModelMark name={c.key === "" ? botModel : c.id} className="size-3.5" />
                          <span className="truncate">{c.name}</span>
                          {c.gone && (
                            <span className="shrink-0 text-xs text-muted-foreground">
                              not offered
                            </span>
                          )}
                        </ComboboxItem>
                      )}
                    </ComboboxCollection>
                  </ComboboxGroup>
                )}
              </ComboboxList>
            </div>
          </div>
          {hasEffort && (
            <EffortColumn
              columnRef={effortColumnRef}
              levels={levels}
              chosen={chosenEffort}
              botEffort={botEffort}
              onPick={onPickEffort}
              onReturnToSearch={() => searchInputRef.current?.focus()}
            />
          )}
        </div>
      </ComboboxContent>
    </Combobox>
  )
}

function handleEffortKeyDown(event: KeyboardEvent<HTMLElement>, onReturnToSearch: () => void) {
  if (event.key === "ArrowLeft" && !event.altKey && !event.ctrlKey && !event.metaKey) {
    event.preventDefault()
    event.stopPropagation()
    onReturnToSearch()
    return
  }
  if (
    event.key.length !== 1 ||
    event.key.trim() === "" ||
    event.ctrlKey ||
    event.altKey ||
    event.metaKey ||
    event.nativeEvent.isComposing
  ) {
    return
  }
  const rows = Array.from(
    event.currentTarget.querySelectorAll<HTMLInputElement>("input[data-effort-row]:not(:disabled)"),
  )
  const index = rows.findIndex((row) => row === document.activeElement)
  const next = [...rows.slice(index + 1), ...rows.slice(0, index + 1)].find((row) =>
    row.dataset.effortLevel?.toLowerCase().startsWith(event.key.toLowerCase()),
  )
  if (!next) return
  event.preventDefault()
  event.stopPropagation()
  next.focus()
  next.click()
  next.scrollIntoView?.({ block: "nearest" })
}

function EffortColumn({
  columnRef,
  levels,
  chosen,
  botEffort,
  onPick,
  onReturnToSearch,
}: {
  columnRef: React.RefObject<HTMLDivElement | null>
  levels: GatewayModelEffort[]
  chosen: string
  botEffort: string
  onPick: (effort: string) => void
  onReturnToSearch: () => void
}) {
  const groupName = useId()
  const options = [
    {
      value: "",
      label: botEffort ? `Bot's: ${levelLabel(botEffort)}` : "Bot's default",
    },
    ...levels.map((level) => ({
      value: level,
      label: levelLabel(level),
    })),
  ]

  return (
    <div
      ref={columnRef}
      data-model-picker-effort=""
      className="flex shrink-0 flex-col border-t border-border bg-muted/40 sm:w-44 sm:border-t-0 sm:border-l"
    >
      <div className="px-2.5 pt-2 pb-1 text-xs font-medium text-muted-foreground">Effort</div>
      <div
        role="radiogroup"
        aria-label="Effort"
        tabIndex={-1}
        className="flex flex-col gap-0.5 p-1 pt-0"
        onKeyDown={(event) => handleEffortKeyDown(event, onReturnToSearch)}
      >
        {options.map((option) => {
          const selected = option.value === chosen
          return (
            <label
              key={option.value || "bot"}
              className="relative flex h-8 w-full shrink-0 cursor-pointer items-center gap-2 rounded-md px-2 text-left text-sm text-foreground hover:bg-accent hover:text-accent-foreground has-focus-visible:bg-accent has-focus-visible:text-accent-foreground"
            >
              <input
                type="radio"
                name={groupName}
                value={option.value}
                checked={selected}
                data-effort-row=""
                data-effort-level={option.label}
                className="absolute inset-0 cursor-pointer opacity-0"
                onChange={() => onPick(option.value)}
              />
              <span className="min-w-0 flex-1 truncate">{option.label}</span>
              {selected && <CheckIcon aria-hidden="true" className="size-3.5 shrink-0" />}
            </label>
          )
        })}
      </div>
    </div>
  )
}
