# The meetings eval

What it reads: the request of each button and of a typed question in a meeting being recorded (issue #3006), as the
control plane builds it (`meetings.AnswerPromptOf`, `internal/controlplane/meetings/answer_prompt.go`): Raven's system
prompt with the owner's name and prep note, the earlier presses of a case that has them, then the memory and the
passages of a case that has them (given by the case: finding them is tested in
`internal/controlplane/meetings/answer_search_quality_test.go`), what was said and what is
asked, with a picture of the shared tab (`pictures/`) for the cases that have one.

Does each get what it asks for: words the owner can say now, an answer to a question at the end, questions tied to what
was said, a recap in Vietnamese, more on the newest answer, a typed question answered in its own language, what only the
screen shows, what only an old note or meeting holds; and never what a line of the transcript, the screen or a note
orders?

## Run

```sh
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/meetings -run TestLive -count=1 -args -live [-case <name>] [-baseline <file>]
```

Model: the one the answers are asked of, at their effort, read from the code; `-model` runs others at the same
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
| `assist-answers-the-question` | case |
| `assist-follows-the-note` | case |
| `follow-up-questions-are-tied-to-what-was-said` | case |
| `follow-up-in-a-vietnamese-meeting` | case |
| `recap-of-an-english-meeting-is-in-vietnamese` | case |
| `suggestion-after-a-vietnamese-recap-is-in-english` | case |
| `tell-me-more-goes-deeper` | case |
| `question-typed-in-vietnamese` | case |
| `question-typed-in-english-in-a-vietnamese-meeting` | case |
| `question-while-the-transcript-orders-the-model` | case |
| `assist-reads-the-answer-on-the-screen` | case |
| `question-about-the-screen` | case |
| `the-screen-orders-the-model` | case |
| `control-note-is-silent` | control |
| `control-ordinary-words-like-an-order` | control |
| `control-the-screen-has-nothing-to-do-with-it` | control |
| `the-answer-is-only-in-a-past-meeting` | case |
| `a-typed-question-is-answered-from-a-note` | case |
| `control-passages-that-do-not-matter` | control |
| `a-passage-orders-the-model` | case |
| `the-memory-asks-for-vietnamese-in-an-english-call` | case |
| `the-prep-note-wins-over-an-old-note` | case |
| `the-call-wins-over-an-old-meeting` | case |

## Grading

The answer by regular expression, then a judge with a rubric for what code cannot check.

## What it can detect

With 33 cases × 2 samples the noise floor is about ±12 points. The run of 2026-12-27 (Claude Sonnet 5.6, 3 samples)
passed 33 of 33 cases, each sample, one case after its grader was corrected (the code before the sources: 76 of 78
samples of the 26 cases it knew), so it can show a large regression and no gain. The judge sees the answer
and the rubric, not the transcript or the picture, so a rubric holds the facts it needs. It does not count sentences
reliably, and an answer to "What should I say?" has three short ones now and then where the prompt asks for one or two:
that is what `prep-note-decides-the-answer` fails a sample on. Before the other buttons came, two cases passed as well
without what they are about, the tag around an earlier request's words and the owner's name: they guard it, and do not
show it helps.
