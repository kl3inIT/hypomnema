import { firstLine } from "./text"

// markdownText is markdown as the words it shows, its lines kept: links by their text, no list marks, headings,
// code ticks or emphasis. Copied from t3code (MIT, Copyright (c) 2026 T3 Tools Inc., https://github.com/pingdotgg/t3code;
// packages/client-runtime/src/state/subagentDisplay.ts, markdownText), which shows a subagent's result on its card so.
export function markdownText(markdown: string): string {
  return (
    markdown
      .replace(/!?\[([^\]]+)\]\((?:\\.|[^\\()]|\((?:\\.|[^\\()])*\))*\)/g, "$1")
      .replace(/^[ \t]*[-*][ \t]+/gm, "")
      .replace(/^[ \t]{0,3}#{1,6}[ \t]+(?=\S)/gm, "")
      // Odd parts are code spans, where `*` and `_` are literal.
      .split(/(`[^`\n]+`)/)
      .map((part, index) =>
        index % 2 === 1
          ? part.slice(1, -1)
          : part
              .replace(/`/g, "")
              // Delimiters must hug words, which leaves globs, products and snake_case alone.
              .replace(/(?<![\w*\\/])(\*{2,3})(?=[^\s*/])([^\n]+?)(?<=[^\s*/])\1(?![\w*/])/g, "$2")
              .replace(
                /(?<![\w*\\/])([*_])(?=[\p{L}\p{N}"'(])([^*_\n]+?)(?<=[^\s*_/])\1(?![\w*/])/gu,
                "$2",
              ),
      )
      .join("")
  )
}

// A spec that opens by naming its issue's link says nothing a title can show (issue #2631).
const issueLead = /^do issue\s+\S+[\s:.,;–—-]*/iu

// taskTitle is what the chat names a Task by: the short title the coordinator gave it, else its spec's first line
// with words in it, without markdown or a leading "Do issue <url>" (issue #2631).
export function taskTitle(task: { title?: string; spec: string }, max = 80): string {
  const given = task.title?.trim()
  if (given) return firstLine(given, max)

  for (const line of markdownText(task.spec).split("\n")) {
    const words = line.trim().replace(issueLead, "")
    if (words) return firstLine(words, max)
  }

  return ""
}
