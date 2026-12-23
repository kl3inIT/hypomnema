import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Pencil } from "lucide-react"
import { lazy, Suspense, useRef, useState } from "react"

import "@/api/client"
import {
  getRoleRoutingChainsQueryKey,
  getRoleRoutingOptions,
  getRoleRoutingQueryKey,
} from "@/api/generated/@tanstack/react-query.gen"
import { putRoleRouting } from "@/api/generated/sdk.gen"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ErrorAlert } from "@/components/error-alert"
import { Button } from "@/components/ui/button"
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Spinner } from "@/components/ui/spinner"
import { UnsavedChangesDialog } from "@/components/unsaved-changes-dialog"
import { useUnsavedGuard } from "@/hooks/use-unsaved-guard"
import { said } from "@/lib/said"

const YamlEditor = lazy(() => import("./yaml-editor"))

// RoleRoutingEditor edits every role's chains as the one YAML document the server stores, what
// `hypomnema roles routing-apply` sends (issue #2874). It sits inside the profile's form, so it has no form of its own
// and each of its buttons is type="button": a submit here would bubble to the profile's through React's portal.
export function RoleRoutingEditor() {
  const [open, setOpen] = useState(false)
  // draft is null until the document is edited.
  const [draft, setDraft] = useState<string | null>(null)
  // typed is draft as the answer to a save finds it: what was typed after the send is not saved.
  const typed = useRef<string | null>(null)
  const [asking, setAsking] = useState(false)
  const queryClient = useQueryClient()
  const stored = useQuery({
    ...getRoleRoutingOptions(),
    enabled: open,
    // Not read again under an edit; opening the sheet drops this read for a new one.
    staleTime: Infinity,
  })
  const save = useMutation({
    mutationFn: async (source: string) => {
      await putRoleRouting({ body: { source } })
    },
    onSuccess: async (_, sent) => {
      if (typed.current === sent) close()
      else queryClient.setQueryData(getRoleRoutingQueryKey(), { source: sent })
      said("Saved role routing")
      await queryClient.invalidateQueries({ queryKey: getRoleRoutingChainsQueryKey() })
    },
  })
  const source = stored.data?.source
  const dirty = draft !== null && draft !== source
  const guard = useUnsavedGuard(dirty)

  function edit(next: string | null) {
    typed.current = next
    setDraft(next)
  }

  function show() {
    // A save replaces the whole document: an earlier read would undo a change made since.
    queryClient.removeQueries({ queryKey: getRoleRoutingQueryKey() })
    setOpen(true)
  }

  function close() {
    setOpen(false)
    edit(null)
    save.reset()
  }

  return (
    <>
      <Button type="button" variant="outline" size="sm" onClick={show}>
        <Pencil data-icon="inline-start" />
        Edit routing
      </Button>
      <Sheet
        open={open}
        onOpenChange={(next) => {
          // Closing forgets the save under way, and a second one could then run beside it.
          if (next || save.isPending) return
          if (dirty) setAsking(true)
          else close()
        }}
      >
        <SheetContent side="right" size="lg">
          <SheetHeader>
            <SheetTitle>Role routing</SheetTitle>
            <SheetDescription>
              One document holds every role&apos;s chains. A combo is an entry of the model-gateway
              provider with the combo&apos;s name as its model.
            </SheetDescription>
          </SheetHeader>
          <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-4 pb-4">
            <ErrorAlert error={stored.error ?? save.error} />
            {source === undefined ? (
              !stored.error && <Spinner />
            ) : (
              <Suspense fallback={<Spinner />}>
                <YamlEditor
                  id="role-routing-yaml"
                  label="Role routing (YAML)"
                  value={draft ?? source}
                  onChange={(next) => {
                    // reset drops the pending state too.
                    if (!save.isPending) save.reset()
                    edit(next)
                  }}
                />
              </Suspense>
            )}
          </div>
          <SheetFooter>
            <div className="flex justify-end gap-2">
              <Button
                type="button"
                variant="outline"
                disabled={save.isPending}
                onClick={() => (dirty ? setAsking(true) : close())}
              >
                Cancel
              </Button>
              <Button
                type="button"
                disabled={!dirty || save.isPending}
                onClick={() => save.mutate(draft ?? "")}
              >
                {save.isPending && <Spinner data-icon="inline-start" />}
                Save routing
              </Button>
            </div>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={asking}
        onOpenChange={setAsking}
        title="Discard routing edits?"
        consequence="The stored routing stays as it was."
        cancel="Keep editing"
        action="Discard edits"
        run={close}
      />
      <UnsavedChangesDialog guard={guard} />
    </>
  )
}
