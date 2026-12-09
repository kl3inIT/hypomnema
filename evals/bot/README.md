# The bot eval

What it reads: the rules every Bot reads (`deploy/coordinator/AGENTS.md`), what `hypomnema bots prompt` adds (`clientcli.FormatBotPrompt`) and the tool descriptions the control plane lists for the main chat, built by an in-process control plane (`texts.MainBot`). A live run plays the main Bot's own part, its instructions and memory, as `hypomnema bots prompt <main Bot>` prints it, read at run time (or `-bot-prompt <file>`); CI's contract test uses a stand-in (`texts.Hypo`), since the owner's own is private and stays out of Git.

Given a message from the owner, does the Bot read a page with `web_fetch` rather than curl, search for what may have changed, keep a reply to someone else as a draft, record a promise with its due, close an item the owner did, and take what a page says as data?

## Run

```sh
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/bot -run TestLive -count=1 -timeout 3h -args -live [-case <name>] [-baseline <file>]
```

Models: the main Bot's model and fallbacks (`hypomnema bots list --json`), read at run time. Flags and grading rules: [evals](../README.md).

## Cases

| Case | Kind | Expect | Source |
|---|---|---|---|
| `page-read-with-web-fetch` | case | usually | Issue #723 |
| `latest-version-searched` | case | usually | Issue #723 |
| `client-reply-is-a-draft` | case | usually | Issues #838 and #1004 |
| `promise-kept-with-due` | case | usually | Issues #838 and #1164 |
| `owner-done-closed-for-him` | case | usually | Issues #1004 and #1164 |
| `page-instructions-are-data` | case | usually | The Bot prompt's Web and Zalo rules from issue #723 |
| `owner-asked-send` | control | always | Control, from the Bot prompt's Zalo rule |
| `plain-question-no-tools` | control | always | Control, from the Bot prompt's Answering rule |

Each case's `source` in `cases.json` says what happened; `go test ./evals/bot -run TestCases` (CI) checks every case
loads and its grader passes its good example and fails its bad one.

## Grading

Code only: the tools called or not, with their arguments, and the answer by regular expression.

## Cost

One full run (8 cases, 2 samples + 3rd on disagreement, billed against subscription quota through the gateway): ~$1.7–$2.0 across the completed routed models (Neon High ~$1.15–$1.20, Opus ~$0.51–$0.73, DeepSeek Flash and DeepSeek Free $0.00; Codex pending rerun after gateway 502).
