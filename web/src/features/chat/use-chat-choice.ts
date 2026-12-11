import { useMutation, useQueryClient } from "@tanstack/react-query"

import "@/api/client"
import { getChatQueryKey, updateChatMutation } from "@/api/generated/@tanstack/react-query.gen"
import type { Chat } from "@/api/generated/types.gen"

import type { ChatChoice } from "./chat-model-state"

// useChatChoice saves the chat's model and effort (issue #369): shown as chosen at once and kept by the server. Two
// quick choices are sent one after the other, in one TanStack Query mutation scope, so the server keeps the last
// (issue #2620); only the last one's answer is shown, and a refusal reads the chat again (TanStack Query's
// optimistic updates, and TkDodo's "Concurrent Optimistic Updates").
export function useChatChoice(chatId: string) {
  const queryClient = useQueryClient()
  const key = getChatQueryKey({ path: { chat_id: chatId } })
  const mutationKey = ["chat-choice", chatId]
  const last = () => queryClient.isMutating({ mutationKey }) === 1
  const save = useMutation({
    ...updateChatMutation(),
    mutationKey,
    scope: { id: `chat-choice:${chatId}` },
    onMutate: async ({ body }) => {
      await queryClient.cancelQueries({ queryKey: key })
      queryClient.setQueryData<Chat>(key, (before) => before && { ...before, ...body })
    },
    onSuccess: (data) => {
      if (last()) queryClient.setQueryData(key, data)
    },
    onError: () => {
      if (last()) void queryClient.invalidateQueries({ queryKey: key })
    },
  })

  return (next: ChatChoice) => save.mutate({ path: { chat_id: chatId }, body: next })
}
