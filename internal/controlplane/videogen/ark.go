package videogen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Volcengine Ark's video tasks: POST /contents/generations/tasks makes one and answers its id, GET
// /contents/generations/tasks/{id} reads it (bifrost core/providers/byteplus/types.go:100-160; openclaw
// extensions/byteplus/video-generation-provider.ts:120-215; litellm volcengine/videos/transformation.py). The model
// is a model's name or an endpoint id (ep-…), sent as it is.

// Ark's task statuses (bifrost core/providers/byteplus/types.go:126-133).
const (
	arkQueued    = "queued"
	arkRunning   = "running"
	arkSucceeded = "succeeded"
	arkFailed    = "failed"
	arkCancelled = "cancelled" //nolint:misspell // Ark's status
	arkExpired   = "expired"
)

// maxArkAnswer bounds an answer of Ark's API: a task is a few hundred bytes.
const maxArkAnswer = 1 << 20

type arkContent struct {
	Type      string    `json:"type"`
	Text      string    `json:"text,omitempty"`
	ImageURL  *arkMedia `json:"image_url,omitempty"`
	VideoURL  *arkMedia `json:"video_url,omitempty"`
	AudioURL  *arkMedia `json:"audio_url,omitempty"`
	DraftTask *arkDraft `json:"draft_task,omitempty"`
	Role      string    `json:"role,omitempty"`
}

type arkDraft struct {
	ID string `json:"id"`
}

type arkMedia struct {
	URL string `json:"url"`
}

type arkCreate struct {
	Model         string       `json:"model"`
	Content       []arkContent `json:"content"`
	Duration      int          `json:"duration,omitempty"`
	Resolution    string       `json:"resolution,omitempty"`
	Ratio         string       `json:"ratio,omitempty"`
	GenerateAudio *bool        `json:"generate_audio,omitempty"`
	Seed          *int64       `json:"seed,omitempty"`
	Draft         bool         `json:"draft,omitempty"`
	// OmniReferenceTaskType is what a references request does, which Ark checks at once rather than after the task
	// started (its create-task reference); empty: auto.
	OmniReferenceTaskType string `json:"omni_reference_task_type,omitempty"`
}

type arkErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// arkTask is a task as GET answers it.
type arkTask struct {
	ID      string        `json:"id"`
	Model   string        `json:"model"`
	Status  string        `json:"status"`
	Error   *arkErrorBody `json:"error"`
	Content *struct {
		VideoURL string `json:"video_url"`
	} `json:"content"`
	Seed       *int64 `json:"seed"`
	Resolution string `json:"resolution"`
	Ratio      string `json:"ratio"`
	// Duration is a number in the list and, by some accounts, a string in a single task (TanStack's
	// ai-byteplus wire-types.ts:252); both are read.
	Duration              json.Number `json:"duration"`
	CreatedAt             int64       `json:"created_at"`
	ExecutionExpiresAfter int64       `json:"execution_expires_after"`
	Usage                 *struct {
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
}

// arkError is a refusal of Ark's API.
type arkError struct {
	Status  int
	Code    string
	Message string
}

func (e *arkError) Error() string {
	msg := fmt.Sprintf("HTTP %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}

	if e.Message != "" {
		msg += ": " + e.Message
	}

	return msg
}

// keys says whether another key may get past the refusal: one of the key (401, 403) or of its limit (429), as the
// speech keys move on (speech/rest.go:168-198, failed).
func (e *arkError) keys() bool {
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden ||
		e.Status == http.StatusTooManyRequests
}

// caller says whether the request itself was refused (another 4xx), which no key gets past.
func (e *arkError) caller() bool {
	return !e.keys() && e.Status >= http.StatusBadRequest && e.Status < http.StatusInternalServerError
}

// createBody is a request as Ark's create takes it (Ark's create-task reference, content): the prompt, then each
// input in its order with its role, a frame inline as a data URL and a reference by the address Ark fetches it at.
// No input sends camera_fixed, which Seedance 2.5 refuses (probe row 16), and a ratio is sent only when asked.
func createBody(model string, req Request, addresses map[int]string) arkCreate {
	body := arkCreate{
		Model: model, Content: []arkContent{{Type: "text", Text: req.Prompt}}, Duration: req.Duration,
		Resolution: req.Resolution, Ratio: req.Ratio, GenerateAudio: req.Audio, Seed: req.Seed, Draft: req.Draft,
		OmniReferenceTaskType: req.Task,
	}

	for i, in := range req.Inputs {
		c := arkContent{Type: "image_url", Role: in.Role}

		switch in.Role {
		case RoleReferenceVideo:
			c.Type, c.VideoURL = "video_url", &arkMedia{URL: addresses[i]}
		case RoleReferenceAudio:
			c.Type, c.AudioURL = "audio_url", &arkMedia{URL: addresses[i]}
		case RoleReferenceImage:
			c.ImageURL = &arkMedia{URL: addresses[i]}
		default:
			c.ImageURL = &arkMedia{URL: dataURL(in)}
		}

		body.Content = append(body.Content, c)
	}

	return body
}

// finalBody makes a final from a draft: only the draft's task and the resolution, since Ark reuses the draft's
// prompt, media, length, ratio, seed and sound and refuses them sent again (Ark's Seedance 2.5 guide, draft mode;
// BeyondPilot#1156, design decision 5).
func finalBody(model, draftTask, resolution string) arkCreate {
	return arkCreate{
		Model: model, Content: []arkContent{{Type: "draft_task", DraftTask: &arkDraft{ID: draftTask}}},
		Resolution: resolution,
	}
}

// create makes a task and answers its id.
func (s *Service) create(ctx context.Context, key string, body arkCreate) (string, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("writing the request: %w", err)
	}

	var out struct {
		ID string `json:"id"`
	}

	if err := s.ark(ctx, key, http.MethodPost, "/contents/generations/tasks", raw, &out); err != nil {
		return "", err
	}

	if out.ID == "" {
		return "", errors.New("the answer named no task")
	}

	return out.ID, nil
}

// deleteTask cancels a task, which Ark does only while it is queued (probe row 18).
func (s *Service) deleteTask(ctx context.Context, key, id string) error {
	return s.ark(ctx, key, http.MethodDelete, "/contents/generations/tasks/"+url.PathEscape(id), nil, nil)
}

// task reads a task.
func (s *Service) task(ctx context.Context, key, id string) (arkTask, error) {
	var t arkTask

	err := s.ark(ctx, key, http.MethodGet, "/contents/generations/tasks/"+url.PathEscape(id), nil, &t)

	return t, err
}

func (s *Service) ark(ctx context.Context, key, method, path string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, s.cfg.ArkURL+path, reader)
	if err != nil {
		return fmt.Errorf("making the request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+key)

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := s.cfg.Client.Do(req)
	if err != nil {
		return fmt.Errorf("asking Ark: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxArkAnswer))
	if err != nil {
		return fmt.Errorf("reading Ark's answer: %w", err)
	}

	if resp.StatusCode/100 != 2 {
		e := &arkError{Status: resp.StatusCode}

		var refused struct {
			Error arkErrorBody `json:"error"`
		}
		if json.Unmarshal(raw, &refused) == nil {
			e.Code, e.Message = refused.Error.Code, refused.Error.Message
		}

		if e.Message == "" {
			e.Message = strings.TrimSpace(string(raw[:min(len(raw), 300)]))
		}

		return e
	}

	if out == nil {
		return nil
	}

	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("reading Ark's answer: %w", err)
	}

	return nil
}

// stateOf maps a task's status: queued and running go on, succeeded is done, failed, canceled and expired fail
// (bifrost core/providers/byteplus/videos.go:177-188; litellm's _STATUS_MAP). An unknown status is an error, never
// polled forever (litellm volcengine/videos/transformation.py _task_status; openclaw's byteplus provider throws on
// it too).
func stateOf(status string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case arkQueued:
		return Queued, nil
	case arkRunning:
		return Running, nil
	case arkSucceeded:
		return Succeeded, nil
	case arkFailed, arkCancelled, arkExpired:
		return Failed, nil
	default:
		return "", fmt.Errorf("unknown task status %q from Ark", status)
	}
}

// expiresAt is the task's deadline as Ark says it: execution_expires_after seconds from its creation.
func (t arkTask) expiresAt() (time.Time, bool) {
	if t.CreatedAt <= 0 || t.ExecutionExpiresAfter <= 0 {
		return time.Time{}, false
	}

	return time.Unix(t.CreatedAt+t.ExecutionExpiresAfter, 0), true
}

// failure is why a task failed, as Ark says it.
func (t arkTask) failure() string {
	if t.Error != nil && t.Error.Message != "" {
		if t.Error.Code != "" {
			return t.Error.Code + ": " + t.Error.Message
		}

		return t.Error.Message
	}

	return "the task " + t.Status
}
