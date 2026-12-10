import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test, vi } from "vitest"

import { MessageFiles } from "./message-files"

const readWorkspaceRaw = vi.hoisted(() => vi.fn<(options: unknown) => Promise<unknown>>())
vi.mock("@/api/generated/sdk.gen", async (actual) => ({
  ...(await actual<object>()),
  readWorkspaceRaw,
}))

describe("MessageFiles", () => {
  test("clicking a sent image opens it large in the shared dialog and Escape closes it", async () => {
    const user = userEvent.setup()
    const createObjectURL = vi
      .spyOn(URL, "createObjectURL")
      .mockReturnValue("blob:http://localhost/sent-image")
    const revokeObjectURL = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {})
    readWorkspaceRaw.mockResolvedValueOnce({
      data: new Blob([new Uint8Array([137, 80, 78, 71])], { type: "image/png" }),
    })

    try {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
      render(
        <QueryClientProvider client={client}>
          <MessageFiles
            chat="cht_1"
            files={[
              {
                name: "sent-shot.png",
                path: "attachments/cht_1/sent-shot.png",
                size: 8192,
                type: "image/png",
              },
            ]}
          />
        </QueryClientProvider>,
      )

      await user.click(await screen.findByRole("button", { name: "Preview sent-shot.png" }))
      const dialog = screen.getByRole("dialog", { name: "sent-shot.png" })
      expect(dialog).toBeInTheDocument()
      expect(dialog).toHaveTextContent("8 KB")
      expect(dialog.querySelector("img")).toHaveAttribute("src", "blob:http://localhost/sent-image")

      await user.keyboard("{Escape}")
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
    } finally {
      createObjectURL.mockRestore()
      revokeObjectURL.mockRestore()
    }
  })
})
