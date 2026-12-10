import { ChevronRight, CircleAlert } from "lucide-react"

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockHeader,
  CodeBlockTitle,
} from "@/components/ui/code-block"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"

import { plain } from "./generate-state"

// ProviderError is a provider's refusal in plain words with what to do, its raw answer folded below (issue #2505,
// row 6; ComfyUI's Seedance nodes word Ark's codes, nodes_bytedance.py:2569-2640). An answer whose code the Studio
// does not know shows as it is. The fold is shadcn's Collapsible and the answer shadcn's Code Block, with its copy
// button, to paste into a report (issue #2531).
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
          {words && raw ? (
            <>
              <p>{words.hint}</p>
              <Collapsible>
                <div className="-ms-2 mt-1">
                  <CollapsibleTrigger render={<Button type="button" variant="ghost" size="xs" />}>
                    <ChevronRight
                      className="transition-transform [[data-panel-open]_&]:rotate-90"
                      aria-hidden
                    />
                    The provider&apos;s answer
                  </CollapsibleTrigger>
                </div>
                <CollapsibleContent keepMounted>
                  <section aria-label="The provider's answer" className="mt-1.5">
                    <CodeBlock size="sm" variant="destructive">
                      <CodeBlockHeader>
                        <CodeBlockTitle>Raw answer</CodeBlockTitle>
                        <CodeBlockActions>
                          <CodeBlockCopyButton value={raw} />
                        </CodeBlockActions>
                      </CodeBlockHeader>
                      <CodeBlockContent wrap>{raw}</CodeBlockContent>
                    </CodeBlock>
                  </section>
                </CollapsibleContent>
              </Collapsible>
            </>
          ) : (
            raw || "The provider gave no reason."
          )}
        </AlertDescription>
      </Alert>
    </div>
  )
}
