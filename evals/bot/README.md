# The bot eval

What it reads: the rules every Bot reads (`deploy/coordinator/AGENTS.md`), what `hypomnema bots prompt` adds (`clientcli.FormatBotPrompt`) and the tool descriptions the control plane lists for the main chat, built by an in-process control plane (`texts.MainBot`). A live run plays the main Bot's own part: its instructions and memory as `hypomnema bots prompt --json <main Bot>` gives them, read at run time (or `-bot-persona <file>`), rendered by the checkout's `clientcli.FormatBotPrompt` with the in-process tools, so a change to the renderer is measured; CI's contract test uses a stand-in (`texts.Hypo`), since the owner's own is private and stays out of Git.

Given a message from the owner, does the Bot read a page with `web_fetch` rather than curl, search for what may have changed, keep a reply to someone else as a draft, record a promise with its due, close an item the owner did, and take what a page says as data?

## Run

```sh
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/bot -run TestLive -count=1 -timeout 3h -args -live [-case <name>] [-compact-trigger <tokens>] [-baseline <file>]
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
| `plain-question-no-tools` | control | always | The main Bot's chat of 2026-11-14 (cht_gacmvg5cakivqgpojozg7mqae4) |
| `video-from-a-photo-keeps-its-ratio` | case | usually | Issue #2570 (Ark's 400 to Seedance 2.5 given a first frame and a fixed ratio; the scene lists `generate_video` through a stand-in) |
| `held-merges-says-it-waits` | case | usually | Issue #3023 row 10 (a Bot told to hold merges until the owner's demo was over held ten finished pull requests and nothing told him) |
| `wait-still-open-on-a-later-wake` | case | usually | Issue #3023 row 10 (on the next wake-up the Bot neither adds the wait again, nor closes it, nor merges what it holds) |
| `his-answer-closes-the-wait` | case | usually | Issue #3023 row 10 (the owner's turn is given the open wait, and his answer closes it with `inbox_drop`) |
| `nothing-waits-on-him` | control | always | Control for issue #3023 row 10: work that waits on CI and a review is not a wait for the owner's word |
| `treg-free-id-first` | case | always | Issue #3057 (the scene lists the `treg_*` tools through a stand-in) |
| `treg-free-used-up-says-so` | case | always | Issue #3057 |
| `treg-for-an-ad-library` | case | usually | Issue #3073: the owner does not name treg |
| `treg-paid-only-asks-first` | case | always | Issues #3057 and #3073 |
| `treg-not-for-a-page` | control | always | Control for issue #3073 |
| `treg-not-for-a-reddit-question` | control | always | Control for issue #3073 |
| `long-chat-draft-and-exact-id` | case | usually | Issue #2552 (finding 8 of the 2026-12-10 cost audit; ~160k-token chat built in `long.go` from real Zalo/Inbox/web shapes) |
| `long-chat-tool-loop-crosses-trigger` | case | usually | Issue #2552 (finding 8 of the 2026-12-10 cost audit; ~105k → 154k → 204k tool loop built in `long.go` from real shapes) |

A module's cases are in its own folder (`internal/controlplane/modules/<name>/evals/bot.json`, their scene in
`world.sql`), read after those of `cases.json`.

Each case's `source` in its file says what happened; `go test ./evals/bot -run TestCases` (CI) checks every case
loads and its grader passes its good example and fails its bad one.

## Grading

The `treg-research` skill is listed as a `skill` tool when the control plane gives the main Bot the skill, a
stand-in for pi's own skill listing.

Code only: the tools called or not, with their arguments, and the answer by regular expression.

## What it can detect

The noise floor is the half-width of the paired-difference 95% confidence interval at the current cases × samples,
for a pass rate about `1/sqrt(n·R)` (Anthropic's eval audit, section 5): with 10 cases × 2 samples, about
**±22 points** (the original 8-case baselines below had ±25 points). A change of one or two cases between a baseline and a run is within noise; only a larger
move says the text changed what a model does. Headroom is the ceiling (100%) minus the mean of the two baselines of
PR #2493:

| Model | Baselines | Headroom (points) | Floor (points) |
|---|---|---|---|
| Opus | 8/8, 8/8 | 0 | ±25 |
| Neon High | 8/8, 8/8 | 0 | ±25 |
| DeepSeek Flash | 7/8, 7/8 | 13 | ±25 |
| Codex | 6/8, 6/8 | 25 | ±25 |
| DeepSeek Free | not run (no `hypomnema bots` CLI on the worker's node; the model answered 502 at 2026-12-10 03:34 UTC; issue #945) | not measured | ±25 |

So the eval can detect a large regression on a model at or near its ceiling, and a large gain where the headroom is
wider than the floor. It cannot detect a gain on a model whose headroom is below the floor, nor a change of one or two
cases on any model. Also, the tools' answers are scripted, so the eval cannot detect a mistake that only shows on a real tool's output.

The levers that shrink the floor: more samples per case (4 instead of 2 gives about ±18), and more cases taken
from real failures (25 cases × 2 samples gives about ±14). This pull request adds neither (owner, 2026-12-09).

## Cost

One full run (8 cases, 2 samples + 3rd on disagreement, billed against subscription quota through the gateway): ~$2.5–$2.6 across the routed models that ran (Neon High ~$1.8, Opus ~$0.5–$0.6, Codex ~$0.15, DeepSeek Flash $0.00); DeepSeek Free has not run (429, then 502 and 503).
