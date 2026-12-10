import { useQuery } from "@tanstack/react-query"

import "@/api/client"
import { listNodeStatusChangesOptions } from "@/api/generated/@tanstack/react-query.gen"
import type { Node, NodeStatusChange } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Spinner } from "@/components/ui/spinner"
import { since } from "@/lib/time"

const changeVerb: Record<string, string> = {
  active: "Resumed",
  drained: "Drained",
  deleted: "Removed",
}

const actorKind: Record<string, string> = {
  user: "signed in to the web",
  key: "API token",
  bot: "Bot",
  server: "server command",
}

// who names the actor of a change in words: its name when it has one, else its id, and what kind it is.
function who(change: NodeStatusChange) {
  const name = change.actor_name || change.actor

  return `${name} (${actorKind[change.actor_kind] ?? change.actor_kind})`
}

// StatusHistory is a machine's status trail (issue #2557): each drain, resume and removal, newest first, with who
// made it and why, as Kubernetes lists a node's cordon events and Coder's audit log lists who changed a workspace.
export function StatusHistory({ node, onClose }: { node: Node; onClose: () => void }) {
  const changes = useQuery({
    ...listNodeStatusChangesOptions({ path: { node_id: node.id } }),
    select: (page) => page.data,
  })

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>Status history of {node.name}</DialogTitle>
          <DialogDescription>Who drained, resumed or removed it, and why.</DialogDescription>
        </DialogHeader>
        <ErrorAlert error={changes.error} />
        {changes.isPending && <Spinner />}
        {changes.data?.length === 0 && (
          <p className="text-sm text-muted-foreground">No change of its status is recorded.</p>
        )}
        {changes.data && changes.data.length > 0 && (
          <ol aria-label={`Status history of ${node.name}`} className="flex flex-col gap-3">
            {changes.data.map((change) => (
              <li key={change.id} className="flex flex-col gap-0.5 text-sm">
                <span>
                  <span className="font-medium">{changeVerb[change.status] ?? change.status}</span>{" "}
                  by {who(change)}{" "}
                  <time
                    className="text-muted-foreground"
                    dateTime={change.created_at}
                    title={new Date(change.created_at).toLocaleString()}
                  >
                    {since(change.created_at)}
                  </time>
                </span>
                <span className="text-muted-foreground">{change.reason || "No reason given."}</span>
              </li>
            ))}
          </ol>
        )}
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Close</DialogClose>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
