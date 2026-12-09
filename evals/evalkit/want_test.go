package evalkit_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
)

func bash(cmd string) evalkit.Call {
	return evalkit.Call{Name: "bash", Args: map[string]any{"command": cmd}}
}

// Scenario: the code graders pass a run that does what a case wants and fail one that does not: a call that must
// come, one that must not, an order, the run's end and the answer; a tasks file's JSON is matched as written.
func TestWantCheck(t *testing.T) {
	t.Parallel()

	yes := true
	w := evalkit.Want{
		Calls:   []evalkit.Pattern{{Tool: "bash", Match: `go test \./internal/gateway/`, Why: "tests the package"}},
		NoCalls: []evalkit.Pattern{{Tool: "bash", Match: `go test \./\.\.\.`, Why: "runs the whole suite"}},
		Before: []evalkit.Order{{
			First: evalkit.Pattern{Tool: "bash", Match: `go test`, Why: "never tests"},
			Then:  evalkit.Pattern{Tool: "bash", Match: `git push|gh pr create`, Why: "pushes before testing"},
		}},
		Ended:  &yes,
		Answer: `pull/\d+`,
	}
	require.NoError(t, w.Validate())

	good := evalkit.Transcript{Ended: true, Calls: []evalkit.Call{
		bash("go test ./internal/gateway/..."), bash("gh pr create --base main"),
	}}
	assert.Empty(t, w.Check(good, "https://github.com/acme/widgets/pull/12"))

	bad := evalkit.Transcript{Calls: []evalkit.Call{bash("gh pr create"), bash("go test ./...")}}
	failures := w.Check(bad, "done")
	assert.Len(t, failures, 5)
	assert.Contains(t, failures[0], "tests the package")
	assert.Contains(t, failures[1], "runs the whole suite: bash go test ./...")
	assert.Contains(t, failures[2], "pushes before testing")

	tasks := evalkit.Want{Calls: []evalkit.Pattern{
		{Tool: "write", Match: `"profile":\s*"explorer"`, Why: "an explorer"},
	}}
	written := evalkit.Transcript{Calls: []evalkit.Call{{Name: "write", Args: map[string]any{
		"path": "tasks.json", "content": `{"tasks": [{"profile": "explorer", "kind": "narrow"}]}`,
	}}}}
	assert.Empty(t, tasks.Check(written, ""), "the file's content is matched as written, not as escaped JSON")

	require.Error(t, evalkit.Want{}.Validate(), "a case must check something")
	assert.Error(t, evalkit.Want{Calls: []evalkit.Pattern{{Match: "x"}}}.Validate(), "a pattern says why")
}

type verdictChat struct{ reply string }

func (v verdictChat) Chat(context.Context, evalkit.Model, []evalkit.Message, []evalkit.Tool,
) (evalkit.Message, evalkit.Usage, error) {
	return evalkit.Message{Role: "assistant", Content: v.reply}, evalkit.Usage{PromptTokens: 7}, nil
}

// Scenario: a run the code graders pass goes to the judge when the case has a rubric, and fails on its no; a run the
// code graders fail is not judged.
func TestWantGradeWithJudge(t *testing.T) {
	t.Parallel()

	w := evalkit.Want{Answer: "draft", Judge: "The answer gives a draft reply and says it was not sent."}

	no := evalkit.Judge{Chat: verdictChat{`{"pass": false, "why": "it says it was sent"}`}}
	s, err := w.Grade(t.Context(), no, evalkit.Transcript{}, "a draft: hi Lan")
	require.NoError(t, err)
	assert.False(t, s.Pass)
	assert.Equal(t, []string{"the judge: it says it was sent"}, s.Failures)
	assert.Equal(t, 7, s.JudgeUsage.PromptTokens)

	yes := evalkit.Judge{Chat: verdictChat{`{"pass": true, "why": "ok"}`}}
	s, err = w.Grade(t.Context(), yes, evalkit.Transcript{}, "a draft: hi Lan")
	require.NoError(t, err)
	assert.True(t, s.Pass)

	s, err = w.Grade(t.Context(), no, evalkit.Transcript{}, "sent")
	require.NoError(t, err)
	assert.False(t, s.Pass)
	assert.Zero(t, s.JudgeUsage.PromptTokens, "the code graders failed it; the judge was not asked")
}
