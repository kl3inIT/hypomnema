package agenttool

// ToolGenerateVideo is a Bot's video tool (issue #2474, row 4): the control plane's videos made from a prompt
// (controlplane/videogen), listed and called as generate_image is. It returns at once with the job's id, and the
// chat is woken when the job ends, as OpenClaw's video_generate runs in the background and wakes its session
// (src/agents/tools/video-generate-tool.ts:326-327). The reference images are files of the agent's machine, read by
// the tools server there into VideoCall, as generate_image's are.
const ToolGenerateVideo = "generate_video"

// VideoCall is the arguments of a generate_video call as the control plane takes them.
type VideoCall struct {
	Prompt     string `json:"prompt"`
	Duration   int    `json:"duration,omitempty"`
	Resolution string `json:"resolution,omitempty"`
	Ratio      string `json:"ratio,omitempty"`
	// Audio asks for a sound track; nil: the model's default.
	Audio  *bool        `json:"audio,omitempty"`
	Images []VideoImage `json:"images,omitempty"`
}

// VideoImage is a reference image of a video and the role it plays (first_frame, last_frame, reference_image): its
// bytes, base64 in JSON.
type VideoImage struct {
	Role string `json:"role"`
	MIME string `json:"mime_type"`
	Data []byte `json:"data"`
}

// MaxVideoImages bounds the reference images of one call, as the provider does (videogen.MaxImages).
const MaxVideoImages = 9
