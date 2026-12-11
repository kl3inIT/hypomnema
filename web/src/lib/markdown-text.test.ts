import { describe, expect, test } from "vitest"

import { markdownText, taskTitle } from "./markdown-text"

describe("markdown as plain text", () => {
  // Scenario: a worker's result and a spec are markdown; a card shows them as words (issue #2631).
  test("drops the marks and keeps the words", () => {
    expect(
      markdownText("**Done.** The `Usage` page shows [the runs](https://x.test/r) per *runtime*."),
    ).toBe("Done. The Usage page shows the runs per runtime.")
    expect(markdownText("## Summary\n- one\n- two")).toBe("Summary\none\ntwo")
    // A glob, a product and snake_case are not emphasis.
    expect(markdownText("files *.go, 2 * 3 * 4 and worker_error_class")).toBe(
      "files *.go, 2 * 3 * 4 and worker_error_class",
    )
  })
})

describe("a Task's title", () => {
  const spec = (s: string, title?: string) => ({ spec: s, title })

  // Scenario: the coordinator gave the Task a short title; the chat names it by that.
  test("is the title the coordinator gave", () => {
    expect(taskTitle(spec("# #2552: measure it\n\nmore", " #2552 · measure starting cost "))).toBe(
      "#2552 · measure starting cost",
    )
  })

  // Scenario: a Task made without a title (an older one, or one the control plane made) is named by its spec's
  // first line, without markdown or a leading "Do issue <url>".
  test("falls back to the spec's first line, without markdown or the issue's link", () => {
    expect(taskTitle(spec("# #2552: measure the starting cost\n\nRead it."))).toBe(
      "#2552: measure the starting cost",
    )
    expect(
      taskTitle(spec("Do issue https://github.com/acme/widgets/issues/2626: nudge before failing")),
    ).toBe("nudge before failing")
    expect(
      taskTitle(spec("Do issue https://github.com/acme/widgets/issues/2626.\n\nNudge it.")),
    ).toBe("Nudge it.")
    expect(taskTitle(spec("Add the /health handler"), 10)).toBe("Add the /…")
  })
})
