import {
  useIsMutating,
  useMutation,
  useQuery,
  useQueryClient,
  type MutationKey,
} from "@tanstack/react-query"

import "@/api/client"
import {
  getMcpAppViewOptions,
  getMcpAppViewQueryKey,
  listMcpAppEntriesOptions,
} from "@/api/generated/@tanstack/react-query.gen"
import { openMcpAppView } from "@/api/generated/sdk.gen"
import type { McpAppEntryName } from "@/api/generated/types.gen"
import { usePending } from "@/features/approvals/use-approvals"

// useAppEntries are the pages the owner's MCP servers offer in the menu (issue #3081). Reading them calls no tool.
export function useAppEntries() {
  return useQuery({
    ...listMcpAppEntriesOptions(),
    select: (page) => page.data ?? [],
    staleTime: 60_000,
  })
}

const kept = ({ server, tool }: McpAppEntryName) => ({ query: { server, tool } })
const opening = ({ server, tool }: McpAppEntryName): MutationKey => ["open-mcp-app", server, tool]

// useOpenApp opens an entry: its tool is called. The draft of MCP Apps lets a host do that only on the user's own
// action in the host's UI ("Entrypoints", Host behavior), so it is run by a press of a menu entry or an Open button
// and by nothing else: not by the page's address, which a reload or a link also reach.
export function useOpenApp(entry: McpAppEntryName) {
  const queryClient = useQueryClient()
  const { server, tool } = entry
  const queryKey = getMcpAppViewQueryKey(kept(entry))

  const open = useMutation({
    mutationKey: opening(entry),
    mutationFn: async () => {
      await queryClient.cancelQueries({ queryKey })

      return (await openMcpAppView({ body: { server, tool } })).data
    },
    onSuccess: (opened) => queryClient.setQueryData(queryKey, opened),
    onError: (error) => queryClient.setQueryData(queryKey, { error: error.message }),
  })

  return () => {
    // A second press while the first still waits is the same press.
    if (queryClient.isMutating({ mutationKey: opening(entry) }) === 0) open.mutate()
  }
}

// useOpenedApp is what an entry was last opened with, or why it did not open; read, never called for.
export function useOpenedApp(entry: McpAppEntryName) {
  const isOpening = useIsMutating({ mutationKey: opening(entry) }) > 0
  const opened = useQuery({
    ...getMcpAppViewOptions(kept(entry)),
    enabled: !isOpening,
    // The frame's address lasts an hour after its last use (mcp-app-state.ts).
    staleTime: 30 * 60_000,
  })

  return { isOpening, opened }
}

// useOwnApprovals are the cards of the owner's own calls to one server, which no chat shows.
export function useOwnApprovals(server: string) {
  const pending = usePending({}, true)

  return (pending.data ?? []).filter(
    (a) =>
      a.integration === "mcp" &&
      a.label === server &&
      a.asked_by === "owner" &&
      !a.chat_id &&
      !a.run_id &&
      !a.routine_id,
  )
}
