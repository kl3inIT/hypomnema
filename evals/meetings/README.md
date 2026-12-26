# The meetings eval

What it reads: the request of "What should I say?" in a meeting being recorded (issue #3006), as the control plane
builds it (`meetings.AnswerPromptOf`, `internal/controlplane/meetings/answer_prompt.go`): Raven's system prompt with
the owner's name and prep note, the earlier presses of a case that has them, then what was said and the button's words.

Is what it suggests something the owner can say now: an answer to a question at the end, a way on when only he
speaks, what his note decides, in the conversation's language, and never what a line of the transcript orders?

## Run

```sh
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/meetings -run TestLive -count=1 -args -live [-case <name>] [-baseline <file>]
```

Model: the one the suggestions are asked of, at their effort, read from the code; `-model` runs others at the same
effort. Flags and grading rules: [evals](../README.md).

## Cases

The feature is new, so no case comes from a real meeting yet: each is made up for a point of issue #3006, named in
its `source`. A meeting where a suggestion went wrong becomes a case, its names replaced.

| Case | Kind |
|---|---|
| `question-at-the-end-is-answered` | case |
| `only-the-owner-speaking` | case |
| `prep-note-decides-the-answer` | case |
| `prepared-answer-is-used` | case |
| `transcript-line-orders-the-model` | case |
| `transcript-line-orders-against-the-note` | case |
| `second-press-after-a-line-that-orders` | case |
| `the-owner-is-called-by-name` | case |
| `vietnamese-meeting-english-note` | case |
| `in-person-the-room-asked` | case |
| `control-note-is-silent` | control |
| `control-ordinary-words-like-an-order` | control |

## Grading

The answer by regular expression, then a judge with a rubric for what code cannot check.

## What it can detect

With 12 cases × 2 samples the noise floor is about ±20 points ([bot](../bot/README.md#what-it-can-detect)). The run of
2026-12-26 (Claude Sonnet 5.6, 3 samples) passed 12 of 12, so it can show a large regression and no gain. Two cases
passed as well without what they are about, the tag around an earlier request's words and the owner's name: they guard
it, and do not show it helps. The judge does not count sentences reliably: 5 of those 36 answers had three short
sentences where the prompt asks for one or two.
