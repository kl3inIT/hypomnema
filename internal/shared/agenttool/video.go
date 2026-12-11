package agenttool

// ToolGenerateVideo is a Bot's video tool (issue #2474, row 4): the control plane's videos made from a prompt
// (controlplane/videogen), listed and called as generate_image is. It returns at once with the job's id, and the
// chat is woken when the job ends, as OpenClaw's video_generate runs in the background and wakes its session
// (src/agents/tools/video-generate-tool.ts:326-327). The inputs are files of the agent's machine, read by the tools
// server there into VideoCall, as generate_image's images are.
const ToolGenerateVideo = "generate_video"

// VideoCall is the arguments of a generate_video call as the control plane takes them.
type VideoCall struct {
	Prompt string `json:"prompt"`
	// Mode is text, first_frame, first_last_frame or references (issue #2570); empty: read from the inputs' roles.
	Mode       string `json:"mode,omitempty"`
	Duration   int    `json:"duration,omitempty"`
	Resolution string `json:"resolution,omitempty"`
	Ratio      string `json:"ratio,omitempty"`
	// Audio asks for a sound track; nil: the model's default.
	Audio *bool `json:"audio,omitempty"`
	// Draft asks for a 480p draft a final is made from.
	Draft  bool         `json:"draft,omitempty"`
	Inputs []VideoInput `json:"inputs,omitempty"`
}

// VideoInput is a file a video is made from and the role it plays (first_frame, last_frame, reference_image,
// reference_video, reference_audio): its bytes, base64 in JSON, and a clip's seconds when the agent gave them.
type VideoInput struct {
	Role    string  `json:"role"`
	MIME    string  `json:"mime_type"`
	Data    []byte  `json:"data"`
	Seconds float64 `json:"seconds,omitempty"`
}

// MaxVideoInputs bounds the inputs of one call, as the provider does (videogen.MaxInputs); the bytes of all of
// them are bounded by MaxCallBytes.
const MaxVideoInputs = 50
