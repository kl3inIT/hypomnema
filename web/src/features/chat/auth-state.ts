import type {
  Bot,
  ChatMessage,
  Integration,
  IntegrationConnection,
  Secret,
} from "@/api/generated/types.gen"

export type AuthIssue =
  | {
      kind: "integration"
      key: string
      service: Integration
      connection: IntegrationConnection
      title: string
      description: string
    }
  | {
      kind: "secret"
      key: string
      secretName: string
      title: string
      description: string
    }

const secretNameRe = /^[a-z0-9][a-z0-9-]{0,62}$/
const missingSecretPatterns = [
  /(?:missing|unknown|unset)\s+(?:vault\s+)?secret\s+["'`]?([a-zA-Z0-9_-]{2,63})["'`]?/i,
  /secret\s+["'`]?([a-zA-Z0-9_-]{2,63})["'`]?\s+(?:not\s+found|is\s+missing|is\s+not\s+set|does\s+not\s+exist|required)/i,
  /\bvault:([a-z0-9][a-z0-9-]{0,62})\b/i,
]

function normalizeSecretName(raw: string): string | null {
  const normalized = raw.trim().toLowerCase().replaceAll("_", "-")
  return secretNameRe.test(normalized) ? normalized : null
}

// detectMissingSecret scans recent system notices and failed tool outputs for a missing Vault secret name, skipping
// secrets that already exist in the Vault.
export function detectMissingSecret(
  messages: readonly ChatMessage[],
  existingSecrets?: readonly Secret[],
): string | null {
  const existing = new Set((existingSecrets ?? []).map((s) => s.name))

  for (let i = messages.length - 1; i >= Math.max(0, messages.length - 20); i -= 1) {
    const m = messages[i]
    if (!m) continue

    const texts: string[] = []
    if (m.role === "system" && m.text) texts.push(m.text)
    if (m.role === "tool") {
      for (const part of m.parts ?? []) {
        if (part.error && part.output) texts.push(part.output)
      }
    }

    for (const text of texts) {
      for (const pattern of missingSecretPatterns) {
        const match = pattern.exec(text)
        const name = match?.[1] ? normalizeSecretName(match[1]) : null
        if (name && !existing.has(name)) return name
      }
    }
  }

  return null
}

// detectAuthIssues gathers the expired integration/MCP OAuth connections and missing Vault secrets relevant to the
// active chat.
export function detectAuthIssues({
  services,
  bot,
  messages,
  secrets,
}: {
  services: readonly Integration[]
  bot?: Partial<Pick<Bot, "connections">>
  messages: readonly ChatMessage[]
  secrets?: readonly Secret[]
}): AuthIssue[] {
  const issues: AuthIssue[] = []

  const allowedNames = bot?.connections?.limited ? new Set(bot.connections.names ?? []) : null
  for (const service of services) {
    if (service.kind !== "oauth" && service.kind !== "mcp") continue
    for (const connection of service.connections ?? []) {
      if (!connection.sign_in_required) continue
      const connKey = `${service.id}:${connection.label}`
      if (allowedNames) {
        if (!allowedNames.has(connKey)) continue
      } else if (!connection.chats && service.kind !== "mcp") {
        continue
      }

      issues.push({
        kind: "integration",
        key: `integration:${service.id}:${connection.label}`,
        service,
        connection,
        title: `${service.name} (${connection.label}) needs authorization`,
        description:
          service.kind === "mcp"
            ? "Authorize this MCP server so the Bot can keep using its tools."
            : "Your OAuth session expired. Sign in again without leaving this chat.",
      })
    }
  }

  const missingSecret = detectMissingSecret(messages, secrets)
  if (missingSecret) {
    issues.push({
      kind: "secret",
      key: `secret:${missingSecret}`,
      secretName: missingSecret,
      title: `Missing Vault secret: ${missingSecret}`,
      description: "Save this secret to Vault so the Bot can continue right away.",
    })
  }

  return issues
}
