import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useNavigate } from "@tanstack/react-router"
import { MoreHorizontal, Pencil, Trash2 } from "lucide-react"
import { type ReactNode, useRef, useState } from "react"

import "@/api/client"
import { getChatQueryKey, listChatsQueryKey } from "@/api/generated/@tanstack/react-query.gen"
import { deleteChat, updateChat } from "@/api/generated/sdk.gen"
import type { Chat } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { toast } from "@/components/ui/toast"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { useRefreshBots } from "@/features/bots/use-bots"
import { everyCall } from "@/lib/query-keys"
import { cn } from "@/lib/utils"

// ChatMenu is the menu of a chat's row in the sidebar (issue #484), as t3code's Sidebar has a thread's menu with
// Delete (apps/web/src/components/Sidebar.tsx, handleThreadContextMenu). Delete asks first in ConfirmDialog, as the
// Bot page's Removal does; the chat is deleted for good. Deleting the chat that is open goes to its Bot's new chat. A
// file the server could not remove is said in a toast; the chat is deleted all the same. On the row of a Bot that
// stands for its one chat (issue #503) the menu is the Bot's (issue #470): its own items come first, named by label,
// and Delete and Rename say they act on the chat, as OpenMausBot's Bot menu has Pin and its thread's "Delete thread".
// Rename (issue #2455) opens a dialog with the title; a Channel chat, whose title the server keeps, has no Rename.
export function ChatMenu({
  chat,
  current,
  className,
  label = `Actions for ${chat.title}`,
  children,
}: {
  chat: Chat
  current: boolean
  className?: string
  label?: string
  children?: ReactNode
}) {
  const [confirming, setConfirming] = useState(false)
  const [renaming, setRenaming] = useState(false)
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const refreshBots = useRefreshBots()

  // What the server could not remove, read after the dialog's run and said after it closes.
  const left = useRef<string[]>([])

  return (
    <>
      <DropdownMenu>
        <span className={cn("flex has-[[data-popup-open]]:opacity-100", className)}>
          <DropdownMenuTrigger
            render={<Button variant="ghost" size="icon-xs" aria-label={label} />}
          >
            <MoreHorizontal />
          </DropdownMenuTrigger>
        </span>
        <DropdownMenuContent align="end" width="content">
          {children && (
            <>
              {children}
              <DropdownMenuSeparator />
            </>
          )}
          {!chat.channel && (
            <DropdownMenuItem onClick={() => setRenaming(true)}>
              <Pencil /> {children ? "Rename chat" : "Rename"}
            </DropdownMenuItem>
          )}
          <DropdownMenuItem variant="destructive" onClick={() => setConfirming(true)}>
            <Trash2 /> {children ? "Delete chat" : "Delete"}
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      {renaming && <RenameChat chat={chat} onClose={() => setRenaming(false)} />}
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title={`Delete “${chat.title}”?`}
        consequence="This cannot be undone. Runs started here stay."
        action="Delete"
        run={async () => {
          left.current = (await deleteChat({ path: { chat_id: chat.id } })).data.files_left
        }}
        onDone={async () => {
          if (current) await navigate({ to: "/", search: { bot: chat.bot } })
          // Every list of chats, a Bot's on its page too, and the Bots, without waiting: a deleted main chat is no
          // Bot's any more.
          void refreshBots()
          await queryClient.invalidateQueries({ queryKey: everyCall(listChatsQueryKey()) })
          if (left.current.length > 0) {
            toast.add({
              type: "warning",
              title: "Some of the chat's files stayed on the server",
              description: left.current.join("\n"),
            })
          }
        }}
        done="Chat deleted"
      />
    </>
  )
}

// RenameChat is the dialog that gives a chat another title (issue #2455). A refusal, such as a title that starts with
// "Lark:" or "Routine ", shows the server's message and keeps the dialog open.
function RenameChat({ chat, onClose }: { chat: Chat; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [title, setTitle] = useState(chat.title)
  const rename = useMutation({
    mutationFn: async (next: string) =>
      (await updateChat({ path: { chat_id: chat.id }, body: { title: next } })).data,
    onSuccess: async (renamed) => {
      onClose()
      queryClient.setQueryData(getChatQueryKey({ path: { chat_id: chat.id } }), renamed)
      await queryClient.invalidateQueries({ queryKey: everyCall(listChatsQueryKey()) })
    },
  })
  const trimmed = title.trim()
  // The server counts characters, not UTF-16 units, so an input's maxLength would stop an emoji title early.
  const tooLong = [...trimmed].length > 80
  const unchanged = trimmed === "" || trimmed === chat.title

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent showCloseButton={false}>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (!unchanged && !tooLong) rename.mutate(trimmed)
          }}
        >
          <DialogHeader>
            <DialogTitle>Rename chat</DialogTitle>
          </DialogHeader>
          <Field>
            <FieldLabel htmlFor="chat-rename">Title</FieldLabel>
            <Input
              id="chat-rename"
              required
              aria-invalid={tooLong}
              autoComplete="off"
              value={title}
              onChange={(event) => setTitle(event.target.value)}
            />
            {tooLong && <FieldDescription>A title is at most 80 characters.</FieldDescription>}
          </Field>
          <ErrorAlert error={rename.error} />
          <DialogFooter>
            <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
            <Button
              type="submit"
              focusableWhenDisabled={rename.isPending}
              disabled={rename.isPending || unchanged || tooLong}
            >
              {rename.isPending && <Spinner data-icon="inline-start" />}
              Rename
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
