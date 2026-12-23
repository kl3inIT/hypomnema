import { ArrowRight, Pencil, Plus, Route, Search, Trash2 } from "lucide-react"
import { useState } from "react"

import type { GatewayModel } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { ModelMark } from "@/components/icons/model-mark"
import { ListSkeleton } from "@/components/screen-skeleton"
import { SettingsPage } from "@/components/settings-page"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Spinner } from "@/components/ui/spinner"
import { said } from "@/lib/said"

import { ComboSheet, StaleBadge } from "./combo-sheet"
import {
  catalogOf,
  comboRowsOf,
  matchesCombo,
  targetGroups,
  targetKey,
  type ComboRow,
} from "./combos-state"
import { useDeleteGatewayModel, useGatewayModels, useProviders } from "./use-models"

// CombosScreen is Settings -> Combos (/settings/combos, issues #2052 and #2868): the models of the gateway's table,
// each with its targets in the order they are tried, as 9router-go's combos page (combos/ComboCard.svelte) and
// OmniRoute's (dashboard/combos/) list them. Only the owner reaches Settings, as only the owner may change the table
// (clientapi/policy.go PutGatewayModel, DeleteGatewayModel).
export function CombosScreen() {
  const models = useGatewayModels()
  const providers = useProviders()
  const remove = useDeleteGatewayModel()

  const [query, setQuery] = useState("")
  const [open, setOpen] = useState(false)
  const [editing, setEditing] = useState<GatewayModel | undefined>()
  const [deleting, setDeleting] = useState<GatewayModel | null>(null)

  const all = models.data ?? []
  const catalog = models.isSuccess ? catalogOf(all) : undefined
  const rows = comboRowsOf(all, catalog)
  const shown = rows.filter((row) => matchesCombo(row, query))
  const groups = targetGroups(all, providers.data ?? [])

  const edit = (model?: GatewayModel) => {
    setEditing(model)
    setOpen(true)
  }

  const newCombo = (
    <Button onClick={() => edit()}>
      <Plus data-icon="inline-start" />
      New combo
    </Button>
  )

  return (
    <SettingsPage
      title="Combos"
      wide
      description="One model name served from several targets in order. A chain entry names it under the model-gateway provider."
      actions={rows.length > 0 ? newCombo : undefined}
    >
      <ErrorAlert error={models.error ?? providers.error} />
      {models.isPending ? (
        <ListSkeleton rows={3} />
      ) : !models.data ? null : rows.length === 0 ? (
        <Empty>
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <Route />
            </EmptyMedia>
            <EmptyTitle>No combos yet</EmptyTitle>
            <EmptyDescription>
              Make one to serve a model from a free target first and a paid one after it.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{newCombo}</EmptyContent>
        </Empty>
      ) : (
        <div className="flex flex-col gap-3">
          <div className="w-full sm:w-72">
            <InputGroup>
              <InputGroupAddon>
                <Search />
              </InputGroupAddon>
              <InputGroupInput
                type="search"
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                placeholder="Filter combos or targets…"
                aria-label="Filter combos"
                spellCheck={false}
              />
            </InputGroup>
          </div>
          {shown.length === 0 ? (
            <p className="py-6 text-center text-sm text-muted-foreground">No combo matches.</p>
          ) : (
            <ul className="flex flex-col divide-y overflow-hidden rounded-xl border bg-card">
              {shown.map((row) => (
                <ComboItem
                  key={row.model.name}
                  row={row}
                  onEdit={() => edit(row.model)}
                  onDelete={() => {
                    remove.reset()
                    setDeleting(row.model)
                  }}
                />
              ))}
            </ul>
          )}
        </div>
      )}

      <ComboSheet
        open={open}
        onOpenChange={setOpen}
        editing={editing}
        taken={new Set(rows.map((row) => row.model.name))}
        groups={groups}
        catalog={catalog}
      />

      <AlertDialog
        open={deleting !== null}
        onOpenChange={(next) => {
          if (!next && !remove.isPending) setDeleting(null)
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete {deleting?.name}?</AlertDialogTitle>
            <AlertDialogDescription>
              The gateway stops serving it. A chain entry or a client that names it is refused until
              it is made again.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <ErrorAlert error={remove.error} />
          <AlertDialogFooter>
            <AlertDialogCancel disabled={remove.isPending}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={remove.isPending}
              onClick={(event) => {
                event.preventDefault()
                if (!deleting) return
                const name = deleting.name
                remove.mutate(name, {
                  onSuccess: () => {
                    setDeleting(null)
                    said(`Deleted ${name}`)
                  },
                })
              }}
            >
              {remove.isPending && <Spinner data-icon="inline-start" />}
              Delete
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </SettingsPage>
  )
}

function ComboItem({
  row,
  onEdit,
  onDelete,
}: {
  row: ComboRow
  onEdit: () => void
  onDelete: () => void
}) {
  const { model, targets, stale } = row
  const count = targets.length

  return (
    <li data-testid="combo" data-combo={model.name} className="flex flex-col gap-2 px-4 py-3">
      <div className="flex items-start gap-2">
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
          <ModelMark
            name={model.targets[0]?.upstream_model ?? model.name}
            className="size-4 shrink-0"
          />
          <span className="min-w-0 font-mono text-sm font-medium break-all">{model.name}</span>
          <Badge variant="outline">{count === 1 ? "1 target" : `${count} targets`}</Badge>
          {stale > 0 && (
            <Badge variant="warning" data-testid="combo-stale">
              {stale === 1 ? "1 not offered" : `${stale} not offered`}
            </Badge>
          )}
        </div>
        <span className="flex shrink-0 items-center">
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={`Edit ${model.name}`}
            onClick={onEdit}
          >
            <Pencil />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={`Delete ${model.name}`}
            onClick={onDelete}
          >
            <Trash2 />
          </Button>
        </span>
      </div>
      <ol aria-label={`Targets of ${model.name}`} className="flex flex-wrap items-center gap-1.5">
        {targets.map((t, index) => (
          <li
            key={targetKey(t.target)}
            data-testid="combo-target"
            className="flex min-w-0 items-center gap-1.5"
          >
            {index > 0 && (
              <ArrowRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
            )}
            <Badge variant="secondary">
              <span className="text-muted-foreground tabular-nums">{index + 1}.</span>
              <span className="font-mono">{targetKey(t.target)}</span>
            </Badge>
            {t.stale && <StaleBadge provider={t.target.provider} />}
          </li>
        ))}
      </ol>
    </li>
  )
}
