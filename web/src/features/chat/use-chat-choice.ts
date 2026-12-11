import { useQueryClient } from "@tanstack/react-query"

import "@/api/client"
import { getChatQueryKey } from "@/api/generated/@tanstack/react-query.gen"
import { updateChat } from "@/api/generated/sdk.gen"
import type { Chat } from "@/api/generated/types.gen"

import type { ChatChoice } from "./chat-model-state"

// useChatChoice saves the chat's model and effort (issue #369): shown as chosen at once, kept by the server, and put
// back as it was when the server refuses them.
export function useChatChoice(chatId: string) {
  const queryClient = useQueryClient()

  return async function choose(next: ChatChoice) {
    const key = getChatQueryKey({ path: { chat_id: chatId } })
    const before = queryClient.getQueryData<Chat>(key)
    if (before) queryClient.setQueryData<Chat>(key, { ...before, ...next })

    try {
      const { data } = await updateChat({ path: { chat_id: chatId }, body: next })
      queryClient.setQueryData(key, data)
    } catch {
      if (before) queryClient.setQueryData(key, before)
    }
  }
}
