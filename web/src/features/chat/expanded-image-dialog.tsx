import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

import { formatSize } from "./attachments"

// Lightbox dialog for viewing an image attachment large, shared by composer chips and sent messages
// (t3code's ExpandedImageDialog.tsx; MIT, Copyright (c) 2026 T3 Tools Inc.,
// https://github.com/pingdotgg/t3code).
export function ExpandedImageDialog({
  open,
  onOpenChange,
  src,
  name,
  size,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  src: string
  name: string
  size: number
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="image">
        <DialogHeader>
          <DialogTitle>{name}</DialogTitle>
          <DialogDescription>{formatSize(size)}</DialogDescription>
        </DialogHeader>
        <img
          src={src}
          alt={name}
          className="block max-h-[calc(100dvh-8rem)] max-w-[calc(92vw-1rem)] rounded-lg object-contain"
        />
      </DialogContent>
    </Dialog>
  )
}
