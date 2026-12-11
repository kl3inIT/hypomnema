package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// A Bot's generate_video (issue #2474, row 4): the control plane's videos (controlplane/videogen), the tool a Bot's
// pi is given beside generate_image and switched as its own family. It returns at once with the job's id, as
// OpenClaw's video_generate hands the task to the background and answers at once
// (src/agents/tools/video-generate-tool.ts:326-327); the chat that asked is woken when the job ends (the control
// plane's OnDone, videogen.DoneText). Its parameters are Hermes' video_generate's (tools/video_generation_tool.py:
// prompt, duration, aspect ratio, resolution, audio) with Ark's modes and input roles (issue #2570). Only a Bot's pi
// in its chat gets it: the wake goes to a chat.

// VideoGeneration makes videos (videogen.Service).
type VideoGeneration interface {
	Generate(ctx context.Context, req videogen.Request) (videogen.Job, error)
}

// WithVideoGeneration gives a Bot's pi generate_video.
func (s *Server) WithVideoGeneration(v VideoGeneration) *Server {
	s.videoGen = v

	return s
}

// videoTool is generate_video's definition, its words OpenClaw's ("call once/request; result returns as a later
// turn that sends the media ... no poll") and Hermes'; its modes and roles are Ark's (issue #2570), the inputs of one
// mode at a time.
func videoTool() agenttool.BrowserTool {
	return agenttool.BrowserTool{
		Name: agenttool.ToolGenerateVideo,
		Description: "Make a short video from a description, and from files when given, through the owner's video " +
			"providers. It returns at once with the video's id; the video takes minutes. End your turn then: do not " +
			"call it again or poll. When the video is done or has failed, a line in this chat wakes you, with the " +
			"MEDIA line that sends it into the chat. Asking again for the same video while it is made returns the " +
			"same id. Use it only when a video is asked for: each video spends the owner's subscription. Write the " +
			"prompt in English, concrete and visual: the subject, the action, the camera, the style and the light. " +
			"Give the inputs of one mode only: a first frame; a first and a last frame; or references (images, " +
			"videos, sound), never with a frame.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
			`"prompt":{"type":"string","minLength":1,"maxLength":4000,"description":"What happens in the video: ` +
			`subject, action, camera, style, light."},` +
			`"mode":{"type":"string","enum":["text","first_frame","first_last_frame","references"],"description":` +
			`"What the video starts from; read from the inputs' roles when left out."},` +
			`"duration":{"type":"integer","minimum":-1,"maximum":30,"description":"Seconds: Seedance 2.5 makes 4 to ` +
			`30, 2.0 4 to 15; -1 lets the model choose; the model's default when left out."},` +
			`"resolution":{"type":"string","enum":["480p","720p","1080p","4k"]},` +
			`"ratio":{"type":"string","enum":["16:9","9:16","4:3","3:4","1:1","21:9","adaptive"],"description":` +
			`"The model's default when left out. Leave it out with a frame: Seedance 2.5 keeps the frame's ratio ` +
			`and refuses another."},` +
			`"audio":{"type":"boolean","description":"Make a sound track; the model's default when left out."},` +
			`"draft":{"type":"boolean","description":"A cheaper 480p draft (Seedance 2.5), which the owner makes ` +
			`final in the Studio. Only when a draft is asked for."},` +
			`"inputs":{"type":"array","maxItems":50,"items":{"type":"object","additionalProperties":false,` +
			`"properties":{"path":{"type":"string","minLength":1,"description":"A file on this machine, absolute or ` +
			`relative to the folder you work in: a PNG, JPEG or WebP image, an MP4 or MOV video, a WAV or MP3 ` +
			`sound; 47 MiB for all together."},` +
			`"role":{"type":"string","enum":["first_frame","last_frame","reference_image","reference_video",` +
			`"reference_audio"],"description":"first_frame or last_frame: the video starts or ends on the image; ` +
			`reference_*: its subject, style, motion or sound. An only image is the first frame when left out."},` +
			`"seconds":{"type":"number","minimum":0,"description":"A video's or a sound's length, when you know it."}},` +
			`"required":["path"]}}},"required":["prompt"]}`),
	}
}

// videoGenerateCall asks for the video and answers with its job. What the request got wrong and why no provider took it are
// the tool's error, for the agent to read; anything else is the control plane's failure.
func (s *Server) videoGenerateCall(w http.ResponseWriter, r *http.Request, a agent, call agenttool.BrowserCall) {
	// Ark's create may take longer than the server's write timeout, as an image does (images.go).
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	var in agenttool.VideoCall
	if json.Unmarshal(orEmpty(call.Arguments), &in) != nil {
		refuse(w, http.StatusBadRequest, "generate_video takes {prompt, mode, duration, resolution, ratio, audio, "+
			"draft, inputs: [{role, mime_type, data, seconds}]}")

		return
	}

	req := videogen.Request{
		Prompt: in.Prompt, Mode: in.Mode, Duration: in.Duration, Resolution: in.Resolution, Ratio: in.Ratio,
		Audio: in.Audio, Draft: in.Draft, By: a.bot, ChatID: a.chatID,
	}

	for i, f := range in.Inputs {
		role := f.Role
		if role == "" && len(in.Inputs) == 1 && strings.HasPrefix(f.MIME, "image/") {
			role = videogen.RoleFirstFrame
		}

		if role == "" {
			answerTool(w, fmt.Sprintf("input %d needs its role: first_frame, last_frame, reference_image, "+
				"reference_video or reference_audio", i+1), true)

			return
		}

		req.Inputs = append(req.Inputs, videogen.Input{Role: role, MIME: f.MIME, Data: f.Data, Seconds: f.Seconds})
	}

	j, err := s.videoGen.Generate(r.Context(), req)

	switch {
	case err == nil:
	case errors.Is(err, videogen.ErrInvalid), errors.Is(err, videogen.ErrUnavailable),
		errors.Is(err, videogen.ErrFailed):
		answerTool(w, err.Error(), true)

		return
	default:
		s.fail(w, r, err)

		return
	}

	// Which Bot asked for a video, and never what it asked for.
	s.logger.InfoContext(r.Context(), "a Bot asked for a video",
		slog.String("event", "agentapi.video_call"), slog.String("agent", a.name), slog.String("id", j.ID),
		slog.Bool("repeat", j.Repeat))

	answerTool(w, videoText(j), false)
}

// videoText says which job was asked for and what comes next.
func videoText(j videogen.Job) string {
	var b strings.Builder

	if j.Repeat {
		b.WriteString("This video was asked for already and is still being made: " + j.ID + " (" + j.State + ").")
	} else {
		b.WriteString("The video " + j.ID + " is asked for (" + j.Provider + ", " + j.Model + ").")
	}

	b.WriteString(" It takes minutes: end your turn now. A line in this chat wakes you when it is done or has failed.")

	return b.String()
}
