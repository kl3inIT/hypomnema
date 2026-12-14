package videogen

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// A capability table per model (issue #2505, row 2; issue #2570, row 1) decides which modes and inputs a request may
// carry and their ranges, as new-api's Seedance plugin keeps one (plugins/tasks/doubao/plugin.js:9-16) and as
// BeyondPilot#1156 does for Seedance 2.5, 2.5 Flash and 2.0 (SeedanceModel.java). The Seedance 2.x rows are Ark's
// create-task reference (https://docs.volcengine.com/docs/82379/1520757, read on 11 December 2026) and the probe of
// issue #2570. A request that asks for what its model does not take is refused with the reason, never sent with the
// input dropped (new-api #8446). A model the table does not know, an Ark endpoint id before Ark has named its model,
// takes every input in the API's ranges, as new-api's DEFAULT_VIDEO_PROFILE does (:21-22), and has no price; its
// modes still exclude each other, which Ark says of every model.

// The modes a video starts from (BeyondPilot#1156, SeedanceMode.java): Ark keeps first frame, first and last frame,
// and references apart ("图生视频-首帧、图生视频-首尾帧、全模态参考生视频…为 3 种互斥场景，不可混用").
const (
	ModeText           = "text"
	ModeFirstFrame     = "first_frame"
	ModeFirstLastFrame = "first_last_frame"
	ModeReferences     = "references"
)

// Modes are every mode, in the order the form shows them.
func Modes() []string { return []string{ModeText, ModeFirstFrame, ModeFirstLastFrame, ModeReferences} }

// ModeRoles are the roles of the inputs a mode takes.
func ModeRoles(mode string) []string {
	switch mode {
	case ModeFirstFrame:
		return []string{RoleFirstFrame}
	case ModeFirstLastFrame:
		return []string{RoleFirstFrame, RoleLastFrame}
	case ModeReferences:
		return []string{RoleReferenceImage, RoleReferenceVideo, RoleReferenceAudio}
	}

	return nil
}

// The tasks of the references mode, Ark's omni_reference_task_type: a new video from the references, an edit of a
// reference video, or an extend of one forward or backward. Left out, Ark tells the task from the inputs and the
// prompt, and fails the task after it started when its ratio or length does not fit (InvalidParameter.
// TaskTypeConstraint); named, it checks them before. Seedance 2.5 alone takes it (Ark's create-task reference,
// "Supported models: Dreamina-Seedance-2.5 series"; byteplus-sa/ark-mcp model_capabilities.py
// SEEDANCE_2_5_TASK_TYPES; ComfyUI offers task_type on its 2.5 nodes only).
const (
	TaskReference = "reference"
	TaskEdit      = "edit"
	TaskExtend    = "extend"
)

// Tasks are every task of the references mode.
func Tasks() []string { return []string{TaskReference, TaskEdit, TaskExtend} }

// ShortestEditSeconds is the shortest video Seedance 2.5 edits ("the video must be 4–30 seconds long").
const ShortestEditSeconds = 4

// framedMode says the output follows a first frame, so Seedance 2.5 takes only an adaptive ratio.
func framedMode(mode string) bool { return mode == ModeFirstFrame || mode == ModeFirstLastFrame }

// AutoDuration is Ark's duration -1: the model picks a whole number of seconds in its range.
const AutoDuration = -1

// ShortestReferenceSeconds is the shortest reference clip Ark takes, video or sound, on every model.
const ShortestReferenceSeconds = 2

// References are what a model takes in the references mode (BeyondPilot#1156, SeedanceModel.References).
type References struct {
	Images int
	Videos int
	Audios int
	// LongestSeconds bounds one clip, and the seconds of all videos, and of all sounds, of one request.
	LongestSeconds int
	// AudioAlone says sound alone is a reference; Seedance 2.0 wants an image or a video beside it.
	AudioAlone bool
}

// Capabilities are what a model takes.
type Capabilities struct {
	// Name is the model's name for people, as ComfyUI (nodes_bytedance.py SEEDANCE_MODELS) and LobeChat
	// (model-bank aiModels/volcengine/video.ts) name it; the model itself when the table does not know it.
	Name string
	// Known says the table knows the model.
	Known       bool
	Resolutions []string
	Ratios      []string
	// FrameRatios are the ratios it takes in a first-frame mode: Seedance 2.5 keeps the frame's ratio and takes
	// only adaptive (probe rows 2 and 5: 400 InvalidParameter.TaskTypeConstraint). Ratios when it takes them all.
	FrameRatios []string
	MinDuration int
	MaxDuration int
	// Auto says it takes duration -1, a length it picks.
	Auto bool
	// Audio says it makes a sound track (generate_audio); Seed that it takes a seed.
	Audio bool
	Seed  bool
	// Modes are the modes it takes.
	Modes      []string
	References References
	// Draft says it makes a 480p draft a final is made from (Seedance 2.5 alone).
	Draft bool
	// Tasks are the references tasks it is told (Tasks), each with Ark's checks: an edit only at an adaptive ratio
	// and duration -1, an extend only at an adaptive ratio. None: the request names no task.
	Tasks []string
	// USDPerMillion is the price of a million output tokens by resolution, where it is known.
	USDPerMillion map[string]float64
}

// DraftResolution is the resolution a draft is made at ("开启样片模式后，仅支持生成 480p 分辨率的 Draft 视频";
// BeyondPilot#1156, finalResolutions).
const DraftResolution = "480p"

// FinalResolutions are the resolutions a final is made at from a draft.
func FinalResolutions() []string { return []string{"1080p", "4k"} }

// TokensPerSecond are the tokens a second of video at a resolution is billed, by Ark's formula width × height × 24
// fps / 1024 at the resolution's 16:9 size (new-api plugin.js:455-464, estimateTokens; Ark's create-task reference
// gives 3840×2160 for 4k).
func TokensPerSecond(resolution string) float64 {
	w, h := 1280.0, 720.0

	switch resolution {
	case "480p":
		w, h = 854, 480
	case "1080p":
		w, h = 1920, 1080
	case "4k":
		w, h = 3840, 2160
	}

	return w * h * 24 / 1024
}

// Cost is what tokens at a resolution cost in dollars; false when the price is not known.
func (c Capabilities) Cost(resolution string, tokens int64) (float64, bool) {
	price, ok := c.USDPerMillion[resolution]
	if !ok || tokens <= 0 {
		return 0, false
	}

	return price * float64(tokens) / 1e6, true
}

// Volcengine bills Seedance by the million tokens in yuan, here in dollars at 7 yuan to the dollar: 2.5 at 70 (480p,
// 720p), 77 (1080p) and 31 (4k), 2.5 Flash at 46 (the owner's reading of
// https://docs.volcengine.com/docs/82379/1544106 on issue #2570); 2.0's are LiteLLM's
// (model_prices_and_context_window.json, volcengine/doubao-seedance-*).
var (
	seedance25Prices      = map[string]float64{"480p": 10, "720p": 10, "1080p": 11, "4k": 31.0 / 7}
	seedance25FlashPrices = map[string]float64{"480p": 46.0 / 7, "720p": 46.0 / 7}
	seedance20Prices      = map[string]float64{"480p": 46.0 / 7, "720p": 46.0 / 7, "1080p": 51.0 / 7}
	seedanceFastPrice     = map[string]float64{"480p": 37.0 / 7, "720p": 37.0 / 7}
	seedanceMiniPrice     = map[string]float64{"480p": 23.0 / 7, "720p": 23.0 / 7}
	lowResolutions        = []string{"480p", "720p"}
	legacyResolutions     = []string{"480p", "720p", "1080p"}
	legacyModes           = []string{ModeText, ModeFirstFrame, ModeFirstLastFrame}
	// 1.0 Pro Fast takes a first frame and text only: "仅支持首帧图和文字描述生成视频，不支持多参考图和首尾帧"
	// (docs.geekai.co 1.0 Pro page, quoting Ark; apimart.ai and laozhang.ai tables agree).
	firstFrameOnlyModes = []string{ModeText, ModeFirstFrame}
)

// The references of each series, from Ark's create-task reference: "Seedance-2.5：参考图片 0–30 张、参考视频 0–10 个、参考
// 音频 0–10 段", "Seedance-2.5-flash：参考图片 0–10 张、参考视频 0–5 个、参考音频 0–5 段", "Seedance-2.0 系列 … 参考图片（0-9
// 张）+ 参考视频（0-3 个）+ 参考音频（0-3 个）… 注意不可单独输入音频"; a clip "[2, 30] s，所有…总时长不超过 30 s" on 2.5 and
// "[2, 15] s … 不超过 15 s" on 2.0.
var (
	seedance25References      = References{Images: 30, Videos: 10, Audios: 10, LongestSeconds: 30, AudioAlone: true}
	seedance25FlashReferences = References{Images: 10, Videos: 5, Audios: 5, LongestSeconds: 30, AudioAlone: true}
	seedance20References      = References{Images: 9, Videos: 3, Audios: 3, LongestSeconds: 15}
)

// models is the table, by the model's family: Ark names a model doubao-seedance-<major>-<minor>[-<kind>]-<date>, and
// a later date of the same family takes the same (BeyondPilot#1156, SeedanceModel.ARK_NAME). The 2.x rows are Ark's
// create-task reference: durations "Seedance-2.5 系列 … 取值范围 [4, 30]；或设置为 -1" and "Seedance-2.0 系列：取值范围
// [4, 15]；或设置为 -1"; resolutions "Seedance-2.5-flash … 可选值 480p、720p", "Seedance-2.0-fast … 480p、720p",
// "Seedance-2.0-mini … 480p、720p"; the frame ratio "首帧或首尾帧生视频 … 默认且仅支持 adaptive" on 2.5 alone; draft
// "模型支持：Seedance-2.5". A seed only 2.5 was seen to take (probe row 10), as BeyondPilot#1156 holds. The 1.x rows
// are new-api's (plugin.js:9-16), LobeChat's and ComfyUI's, kept as they were: Ark's page no longer lists them.
var models = map[string]Capabilities{
	"1-0-pro": {
		Name: "Seedance 1.0 Pro", Resolutions: legacyResolutions, MinDuration: 2, MaxDuration: 12, Seed: true,
		Modes: legacyModes,
	},
	"1-0-pro-fast": {
		Name: "Seedance 1.0 Pro Fast", Resolutions: legacyResolutions, MinDuration: 2, MaxDuration: 12, Seed: true,
		Modes: firstFrameOnlyModes,
	},
	"1-5-pro": {
		Name: "Seedance 1.5 Pro", Resolutions: legacyResolutions, MinDuration: 4, MaxDuration: 12, Audio: true,
		Seed: true, Modes: legacyModes,
	},
	"2-0": {
		Name: "Seedance 2.0", Resolutions: Resolutions, MinDuration: 4, MaxDuration: 15, Auto: true, Audio: true,
		Modes: Modes(), References: seedance20References, USDPerMillion: seedance20Prices,
	},
	"2-0-fast": {
		Name: "Seedance 2.0 Fast", Resolutions: lowResolutions, MinDuration: 4, MaxDuration: 15, Auto: true,
		Audio: true, Modes: Modes(), References: seedance20References, USDPerMillion: seedanceFastPrice,
	},
	"2-0-mini": {
		Name: "Seedance 2.0 Mini", Resolutions: lowResolutions, MinDuration: 4, MaxDuration: 15, Auto: true,
		Audio: true, Modes: Modes(), References: seedance20References, USDPerMillion: seedanceMiniPrice,
	},
	"2-5": {
		Name: "Seedance 2.5", Resolutions: Resolutions, MinDuration: 4, MaxDuration: 30, Auto: true, Audio: true,
		Seed: true, Modes: Modes(), References: seedance25References, Draft: true, FrameRatios: []string{"adaptive"},
		Tasks: Tasks(), USDPerMillion: seedance25Prices,
	},
	"2-5-flash": {
		Name: "Seedance 2.5 Flash", Resolutions: lowResolutions, MinDuration: 4, MaxDuration: 30, Auto: true,
		Audio: true, Modes: Modes(), References: seedance25FlashReferences, FrameRatios: []string{"adaptive"},
		Tasks: Tasks(), USDPerMillion: seedance25FlashPrices,
	},
}

var arkName = regexp.MustCompile(`^doubao-seedance-(\d+-\d+(?:-[a-z]+)*?)-\d{6}$`)

// CapabilitiesOf is what a model takes.
func CapabilitiesOf(model string) Capabilities {
	family := ""
	if m := arkName.FindStringSubmatch(model); m != nil {
		family = m[1]
	}

	c, ok := models[family]
	if !ok {
		return Capabilities{
			Name: model, Resolutions: Resolutions, Ratios: Ratios, FrameRatios: Ratios, MinDuration: MinDuration,
			MaxDuration: MaxDuration, Auto: true, Audio: true, Seed: true, Modes: Modes(),
			References: seedance25References, Draft: true, Tasks: Tasks(),
		}
	}

	c.Known, c.Ratios = true, Ratios
	if c.FrameRatios == nil {
		c.FrameRatios = Ratios
	}

	return c
}

// Takes says whether it takes a mode.
func (c Capabilities) Takes(mode string) bool { return slices.Contains(c.Modes, mode) }

// RefusalError is an input a model does not take: its code and words are BeyondPilot#1156's (SeedanceErrorCode.java), so
// both say the same; Detail names what was asked. It is ErrInvalid.
type RefusalError struct {
	Code   string
	Detail string
}

// The refusals and their words.
var refusalWords = map[string]string{
	RefusedResolution: "This model does not make videos of this resolution.",
	RefusedRatio:      "This model does not take this ratio here; from a first frame Seedance 2.5 takes only adaptive.",
	RefusedDuration:   "This model does not make videos of this length; Auto lets it choose.",
	RefusedSeed:       "This model takes no seed.",
	RefusedAudio:      "This model makes no sound.",
	RefusedModeInputs: "These files do not fit the mode: a first frame takes one image, first and last frame two, " +
		"and references take images, videos and sound, never with a frame.",
	RefusedReferenceLimit: "This model takes fewer references, or shorter ones.",
	RefusedInputTooLarge: "Ark takes an image under 30 MB, sent here up to 20 MB, a video of up to 200 MB and a " +
		"sound of up to 15 MB.",
	RefusedInputType: "Ark takes PNG, JPEG or WebP images, MP4 or MOV videos and WAV or MP3 sound.",
	RefusedDraft:     "Only Seedance 2.5 makes a draft, and only at 480p.",
	RefusedFinal:     "A final is made from a draft Ark made in the last 14 days, at 1080p or 4K.",
	RefusedTask: "An edit or an extend takes the reference video it changes, in the references mode, on " +
		"Seedance 2.5; it keeps that video's ratio, and an edit its length.",
	RefusedNoPublicOrigin: "Ark fetches reference media from this control plane's public address, " +
		"which is not set or is not an https address (HYPOMNEMA_PUBLIC_URL).",
}

// The refusals' codes.
const (
	RefusedResolution     = "SEEDANCE_RESOLUTION_NOT_SUPPORTED"
	RefusedRatio          = "SEEDANCE_RATIO_NOT_SUPPORTED"
	RefusedDuration       = "SEEDANCE_DURATION_OUT_OF_RANGE"
	RefusedSeed           = "SEEDANCE_SEED_NOT_SUPPORTED"
	RefusedAudio          = "SEEDANCE_AUDIO_NOT_SUPPORTED"
	RefusedModeInputs     = "SEEDANCE_MODE_INPUTS_INVALID"
	RefusedReferenceLimit = "SEEDANCE_REFERENCE_LIMIT"
	RefusedInputTooLarge  = "SEEDANCE_INPUT_TOO_LARGE"
	RefusedInputType      = "SEEDANCE_INPUT_TYPE"
	RefusedDraft          = "SEEDANCE_DRAFT_NOT_SUPPORTED"
	RefusedFinal          = "SEEDANCE_FINAL_NOT_AVAILABLE"
	RefusedNoPublicOrigin = "SEEDANCE_NO_PUBLIC_ORIGIN"
	RefusedTask           = "SEEDANCE_TASK_NOT_SUPPORTED"
)

func refused(code, detail string, args ...any) *RefusalError {
	return &RefusalError{Code: code, Detail: fmt.Sprintf(detail, args...)}
}

func (r *RefusalError) Error() string {
	msg := ErrInvalid.Error() + ": " + r.Code + ": " + refusalWords[r.Code]
	if r.Detail != "" {
		msg += " (" + r.Detail + ")"
	}

	return msg
}

// Is makes a refusal ErrInvalid.
func (r *RefusalError) Is(target error) bool { return target == ErrInvalid }

// refuse says why a request asks for what the model does not take; nil when it takes all of it. The request's mode
// is set and its inputs fit the mode's roles (check).
func (c Capabilities) refuse(model string, req Request) error {
	who := c.Name
	if c.Name != model {
		who += " (" + model + ")"
	}

	switch {
	case !c.Takes(req.Mode):
		return refused(RefusedModeInputs, "%s takes the modes %s, not %s", who, strings.Join(c.Modes, ", "), req.Mode)
	case req.Resolution != "" && !slices.Contains(c.Resolutions, req.Resolution):
		return refused(RefusedResolution, "%s makes %s, not %s", who, strings.Join(c.Resolutions, ", "), req.Resolution)
	case req.Ratio != "" && !slices.Contains(c.Ratios, req.Ratio):
		return refused(RefusedRatio, "%s makes the ratios %s, not %s", who, strings.Join(c.Ratios, ", "), req.Ratio)
	case req.Ratio != "" && framedMode(req.Mode) && !slices.Contains(c.FrameRatios, req.Ratio):
		return refused(RefusedRatio, "%s keeps the first frame's ratio: ask %s, not %s", who,
			strings.Join(c.FrameRatios, ", "), req.Ratio)
	case req.Task != "" && !slices.Contains(c.Tasks, req.Task):
		return refused(RefusedTask, "%s is told no task; leave it out and say it in the prompt", who)
	case (req.Task == TaskEdit || req.Task == TaskExtend) && req.Ratio != "adaptive":
		return refused(RefusedRatio, "an %s keeps its video's ratio: ask adaptive, not %s", req.Task, req.Ratio)
	case req.Task == TaskEdit && req.Duration != AutoDuration:
		return refused(RefusedDuration, "an edit keeps its video's length: ask %d, not %d", AutoDuration,
			req.Duration)
	case req.Duration == AutoDuration && !c.Auto:
		return refused(RefusedDuration, "%s makes %d to %d seconds and does not choose its length", who,
			c.MinDuration, c.MaxDuration)
	case req.Duration > 0 && (req.Duration < c.MinDuration || req.Duration > c.MaxDuration):
		return refused(RefusedDuration, "%s makes %d to %d seconds, not %d", who, c.MinDuration, c.MaxDuration,
			req.Duration)
	case req.Audio != nil && *req.Audio && !c.Audio:
		return refused(RefusedAudio, "%s; ask without audio", who)
	case req.Seed != nil && !c.Seed:
		return refused(RefusedSeed, "%s", who)
	case req.Draft && !c.Draft:
		return refused(RefusedDraft, "%s makes no draft", who)
	case req.Draft && req.Resolution != "" && req.Resolution != DraftResolution:
		return refused(RefusedDraft, "a draft is %s, not %s", DraftResolution, req.Resolution)
	}

	if req.Mode == ModeReferences {
		return c.References.refuse(who, req.Task, req.Inputs)
	}

	return nil
}

// refuse checks the references of a request, and of its task, against what the model takes.
func (r References) refuse(who, task string, inputs []Input) error {
	count := map[string]int{}
	seconds := map[string]float64{}

	for i, in := range inputs {
		count[in.Role]++
		seconds[in.Role] += in.Seconds

		if in.Seconds != 0 && (in.Seconds < ShortestReferenceSeconds || in.Seconds > float64(r.LongestSeconds)) {
			return refused(RefusedReferenceLimit, "input %d is %.1f s; %s takes a clip of %d to %d s", i+1,
				in.Seconds, who, ShortestReferenceSeconds, r.LongestSeconds)
		}

		if task == TaskEdit && in.Role == RoleReferenceVideo && in.Seconds != 0 && in.Seconds < ShortestEditSeconds {
			return refused(RefusedReferenceLimit, "input %d is %.1f s; %s edits a video of %d to %d s", i+1,
				in.Seconds, who, ShortestEditSeconds, r.LongestSeconds)
		}
	}

	for _, limit := range []struct {
		role string
		most int
		what string
	}{
		{RoleReferenceImage, r.Images, "images"}, {RoleReferenceVideo, r.Videos, "videos"},
		{RoleReferenceAudio, r.Audios, "sounds"},
	} {
		if count[limit.role] > limit.most {
			return refused(RefusedReferenceLimit, "%s takes up to %d reference %s, not %d", who, limit.most,
				limit.what, count[limit.role])
		}
	}

	for _, role := range []string{RoleReferenceVideo, RoleReferenceAudio} {
		if seconds[role] > float64(r.LongestSeconds) {
			return refused(RefusedReferenceLimit, "%s takes up to %d s of reference %s in all, not %.1f", who,
				r.LongestSeconds, strings.TrimPrefix(role, "reference_"), seconds[role])
		}
	}

	if count[RoleReferenceAudio] > 0 && count[RoleReferenceImage]+count[RoleReferenceVideo] == 0 && !r.AudioAlone {
		return refused(RefusedReferenceLimit, "%s takes sound only beside an image or a video", who)
	}

	return nil
}
