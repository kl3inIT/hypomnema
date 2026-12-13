import { expect, test } from "vitest"

import { cleanupLegacyStorage } from "./cleanup-legacy-storage"

test("removes retired prompt-stash key and preserves unrelated entries", () => {
  window.localStorage.clear()
  window.localStorage.setItem("hypomnema:prompt-stash:v1", JSON.stringify([{ text: "old draft" }]))
  window.localStorage.setItem("hypomnema.theme", "dark")

  cleanupLegacyStorage()

  expect(window.localStorage.getItem("hypomnema:prompt-stash:v1")).toBeNull()
  expect(window.localStorage.getItem("hypomnema.theme")).toBe("dark")
})

test("ignores storage errors without throwing", () => {
  const broken = {
    removeItem() {
      throw new Error("SecurityError")
    },
  }

  expect(() => cleanupLegacyStorage(broken)).not.toThrow()
})
