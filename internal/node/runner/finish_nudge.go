package runner

// FinishNudge is the one follow-up message a worker gets when its turn ended cleanly, with its own words, but without
// calling finish (issue #2626): the runtime sends it on the same session once, and a second miss fails as before.
// It is OpenHands' fake user response and SWE-agent's missing-tool-call requery, both of which name the final tool
// (docs/research/2026-12-11-finish-nudge.md).
const FinishNudge = "Your last turn ended without calling the `finish` tool, so Hypomnema has not received your " +
	"result and will count this Dispatch as failed. If your work is done, call `finish` now with your summary and " +
	"evidence; do not redo the work. If it is not done, continue it, then call `finish`. If you cannot go on, call " +
	"`finish` and say why."

// RuntimeErrorPrefix starts the summary of a worker whose CLI or model call failed, so a runtime error is never
// labelled "stopped without finish", which is kept for a worker that ended its turn in prose (issue #2626).
const RuntimeErrorPrefix = "runtime error: "

// NoFinishPrefix starts the summary of a worker that ended its turn cleanly, twice, without calling finish.
const NoFinishPrefix = "stopped without finish: "
