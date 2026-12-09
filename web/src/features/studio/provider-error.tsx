import { CircleAlert } from "lucide-react"

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"

import { plain } from "./generate-state"

// ProviderError is a provider's refusal in plain words with what to do, its raw answer folded below (issue #2505,
// row 6; ComfyUI's Seedance nodes word Ark's codes, nodes_bytedance.py:2569-2640). An answer whose code the Studio
// does not know shows as it is.
export function ProviderError({
  raw,
  title = "The video was not made",
}: {
  raw: string | undefined
  title?: string
}) {
  const words = plain(raw)

  return (
    <div className="break-words">
      <Alert variant="destructive">
        <CircleAlert />
        <AlertTitle>{words?.title ?? title}</AlertTitle>
        <AlertDescription>
          {words ? (
            <>
              <p>{words.hint}</p>
              <details className="mt-1">
                <summary className="cursor-pointer">The provider&apos;s answer</summary>
                <p className="mt-1 font-mono text-xs">{raw}</p>
              </details>
            </>
          ) : (
            raw || "The provider gave no reason."
          )}
        </AlertDescription>
      </Alert>
    </div>
  )
}
