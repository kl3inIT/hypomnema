package evalkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Judge grades an answer that code cannot check against a rubric, with a model that sees only the rubric and the
// answer: not which text, model or version produced it (t3code's blind review in thread-titles; gemini-cli's
// llm-judge.ts asks for a JSON verdict).
type Judge struct {
	Chat  Chatter
	Model Model
}

const judgeSystem = "You grade one answer against a rubric. Read the rubric, then the answer. Decide only whether " +
	"the answer meets every point of the rubric; do not reward style or length. Reply with one JSON object and " +
	"nothing else: {\"pass\": true or false, \"why\": \"one sentence naming the rubric point that decided\"}."

// Verdict is the judge's grade.
type Verdict struct {
	Pass bool   `json:"pass"`
	Why  string `json:"why"`
}

var jsonObject = regexp.MustCompile(`(?s)\{.*\}`)

// ReadVerdict reads the judge's reply: the first JSON object in it, fenced or not.
func ReadVerdict(reply string) (Verdict, error) {
	obj := jsonObject.FindString(reply)
	if obj == "" {
		return Verdict{}, fmt.Errorf("the judge's reply holds no JSON object: %.200s", reply)
	}

	var v struct {
		Pass *bool  `json:"pass"`
		Why  string `json:"why"`
	}
	if err := json.Unmarshal([]byte(obj), &v); err != nil {
		return Verdict{}, fmt.Errorf("reading the judge's verdict: %w", err)
	}

	if v.Pass == nil {
		return Verdict{}, errors.New("the judge's verdict has no pass")
	}

	return Verdict{Pass: *v.Pass, Why: v.Why}, nil
}

// Grade asks the judge whether answer meets rubric.
func (j Judge) Grade(ctx context.Context, rubric, answer string) (Verdict, Usage, error) {
	if j.Chat == nil {
		return Verdict{}, Usage{}, errors.New("no judge")
	}

	user := "Rubric:\n" + strings.TrimSpace(rubric) + "\n\nAnswer:\n<<<\n" + strings.TrimSpace(answer) + "\n>>>"
	msg, usage, err := j.Chat.Chat(ctx, j.Model, []Message{
		{Role: "system", Content: judgeSystem},
		{Role: "user", Content: user},
	}, nil)
	if err != nil {
		return Verdict{}, usage, err
	}

	v, err := ReadVerdict(msg.Content)

	return v, usage, err
}
