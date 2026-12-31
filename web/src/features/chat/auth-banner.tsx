import { KeyRound, RefreshCw, ShieldAlert, X } from "lucide-react"
import { useState } from "react"

import type { Bot, ChatMessage } from "@/api/generated/types.gen"
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { McpSignInDialog } from "@/features/settings/mcp-sign-in-dialog"
import { SignInDialog } from "@/features/settings/service-sign-in-dialog"
import { useRefreshServices, useServices } from "@/features/settings/use-integrations"
import { useRefreshSecrets, useSecrets } from "@/features/settings/use-secrets"
import { cn } from "@/lib/utils"

import { InlineSecretSheet } from "./inline-secret-sheet"
import { detectAuthIssues } from "./auth-state"

// AuthBanner surfaces expired integration/MCP OAuth sessions and missing Vault secrets directly in the chat dock above
// the composer (issue #2207). A model account that needs a sign-in is left to the Models page (issue #3082).
//
// From:
// - .tmp/t3code/apps/web/src/components/chat/ProviderStatusBanner.tsx:137-246 (inline banner above composer with
//   1-click Sign in + Refresh + keyed Dismiss)
// - .tmp/rakazo/apps/web/src/pages/shell/chat/message-cards.tsx:332-438 (inline Authorize action for expired/missing
//   OAuth/MCP auth without leaving the chat)
export function AuthBanner({
  bot,
  messages,
}: {
  bot?: Partial<Pick<Bot, "connections">>
  messages: readonly ChatMessage[]
}) {
  const services = useServices()
  const secrets = useSecrets()
  const refreshServices = useRefreshServices()
  const refreshSecrets = useRefreshSecrets()
  const [dismissed, setDismissed] = useState<ReadonlySet<string>>(() => new Set())
  const [refreshing, setRefreshing] = useState(false)

  const issues = detectAuthIssues({
    services: services.data ?? [],
    bot,
    messages,
    secrets: secrets.data,
  }).filter((issue) => !dismissed.has(issue.key))

  if (issues.length === 0) return null

  function dismiss(key: string) {
    setDismissed((prev) => {
      const next = new Set(prev)
      next.add(key)
      return next
    })
  }

  async function refreshAll() {
    if (refreshing) return
    setRefreshing(true)
    try {
      await Promise.all([refreshServices(), refreshSecrets()])
    } finally {
      setRefreshing(false)
    }
  }

  return (
    <div className="flex min-w-0 flex-col gap-2" data-testid="auth-banner">
      {issues.map((issue) => {
        const Icon = issue.kind === "secret" ? KeyRound : ShieldAlert

        return (
          <Alert key={issue.key} variant="destructive">
            <Icon aria-hidden="true" />
            <AlertTitle>
              <span className="block break-words">{issue.title}</span>
            </AlertTitle>
            <AlertDescription>
              <div className="flex min-w-0 flex-col gap-2">
                <p className="break-words">{issue.description}</p>
                <div className="flex flex-wrap items-center gap-2">
                  {issue.kind === "integration" && issue.service.kind === "oauth" && (
                    <SignInDialog
                      service={issue.service}
                      connection={issue.connection}
                      trigger={
                        <Button type="button" size="xs">
                          Sign in again
                        </Button>
                      }
                    />
                  )}
                  {issue.kind === "integration" && issue.service.kind === "mcp" && (
                    <McpSignInDialog
                      service={issue.service}
                      connection={issue.connection}
                      trigger={
                        <Button type="button" size="xs">
                          Authorize
                        </Button>
                      }
                    />
                  )}
                  {issue.kind === "secret" && (
                    <InlineSecretSheet
                      defaultName={issue.secretName}
                      onSaved={() => dismiss(issue.key)}
                      trigger={
                        <Button type="button" size="xs">
                          Add secret
                        </Button>
                      }
                    />
                  )}
                  <Button
                    type="button"
                    size="xs"
                    variant="outline"
                    disabled={refreshing}
                    aria-label="Refresh status"
                    onClick={() => void refreshAll()}
                  >
                    <RefreshCw
                      data-icon="inline-start"
                      className={cn(refreshing && "animate-spin motion-reduce:animate-none")}
                    />
                    {refreshing ? "Refreshing…" : "Refresh"}
                  </Button>
                </div>
              </div>
            </AlertDescription>
            <AlertAction>
              <Button
                type="button"
                variant="ghost"
                size="icon-xs"
                aria-label={`Dismiss ${issue.title}`}
                onClick={() => dismiss(issue.key)}
              >
                <X />
              </Button>
            </AlertAction>
          </Alert>
        )
      })}
    </div>
  )
}
