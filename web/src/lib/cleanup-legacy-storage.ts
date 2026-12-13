// Removes retired localStorage keys on boot so removed features do not leave stale data in browsers (issue #2648).
const RETIRED_STORAGE_KEYS = ["hypomnema:prompt-stash:v1"] as const

export function cleanupLegacyStorage(storage?: Pick<Storage, "removeItem">): void {
  try {
    const target = storage ?? window.localStorage
    for (const key of RETIRED_STORAGE_KEYS) {
      target.removeItem(key)
    }
  } catch {
    // Storage unavailable (e.g. restricted sandbox).
  }
}
