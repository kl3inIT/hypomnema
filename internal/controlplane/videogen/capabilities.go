package videogen

import (
	"fmt"
	"slices"
	"strings"
)

// A capability table per model (issue #2505, row 2) decides which inputs a request may carry and their ranges, as
// new-api's Seedance plugin keeps one (plugins/tasks/doubao/plugin.js:9-16) and refuses a resolution its model does not
// offer (:446). A request that asks for what its model does not take is refused with the reason, never sent with the
// input dropped (new-api #8446: an image dropped, a video paid for that was not the one asked). A model the table does
// not know, an Ark endpoint id above all, takes every input in the API's ranges, as new-api's DEFAULT_VIDEO_PROFILE
// does (:21-22), and has no price.

// Capabilities are what a model takes.
type Capabilities struct {
	// Name is the model's name for people, as ComfyUI (nodes_bytedance.py SEEDANCE_MODELS) and LobeChat
	// (model-bank aiModels/volcengine/video.ts) name it; the model itself when the table does not know it.
	Name string
	// Known says the table knows the model.
	Known       bool
	Resolutions []string
	Ratios      []string
	// FrameRatios are the ratios it takes with a first or last frame: Seedance 2.5 keeps the frame's ratio and takes
	// only adaptive (Ark's Seedance 2.5 guide, 2.5_compatibility: InvalidParameter.TaskTypeConstraint after the task
	// is made, so after it is paid for). Ratios when it takes them all.
	FrameRatios []string
	MinDuration int
	MaxDuration int
	// Audio says it makes a sound track (generate_audio); Seed that it takes a seed; FirstFrame that it starts from
	// an image.
	Audio      bool
	Seed       bool
	FirstFrame bool
	// USDPerMillion is the price of a million output tokens by resolution, where it is known.
	USDPerMillion map[string]float64
}

// TokensPerSecond are the tokens a second of video at a resolution is billed, by Ark's formula width × height × 24
// fps / 1024 at the resolution's 16:9 size (new-api plugin.js:455-464, estimateTokens).
func TokensPerSecond(resolution string) float64 {
	w, h := 1280.0, 720.0

	switch resolution {
	case "480p":
		w, h = 854, 480
	case "1080p":
		w, h = 1920, 1080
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

// Volcengine bills Seedance by the million tokens in yuan (new-api plugin.js:466-480 keeps the ratios between its
// tiers); the dollars are LiteLLM's (model_prices_and_context_window.json, volcengine/doubao-seedance-*: its price
// per second divided by the tokens of a second), yuan at 7 to the dollar.
var (
	seedance25Prices  = map[string]float64{"480p": 10, "720p": 10, "1080p": 11}
	seedance20Prices  = map[string]float64{"480p": 46.0 / 7, "720p": 46.0 / 7, "1080p": 51.0 / 7}
	seedanceFastPrice = map[string]float64{"480p": 37.0 / 7, "720p": 37.0 / 7}
	seedanceMiniPrice = map[string]float64{"480p": 23.0 / 7, "720p": 23.0 / 7}
	lowResolutions    = []string{"480p", "720p"}
)

// models is the table: the resolutions and longest durations are new-api's (plugin.js:9-16), the shortest and
// whether a model makes audio and takes a first frame and a seed are LobeChat's (aiModels/volcengine/video.ts) and
// ComfyUI's (nodes_bytedance.py, _seedance2_text_inputs and the 1.x nodes); a duration is capped at the API's 12 s.
var models = map[string]Capabilities{
	"doubao-seedance-1-0-pro-250528": {
		Name: "Seedance 1.0 Pro", Resolutions: Resolutions, MinDuration: 2, MaxDuration: MaxDuration,
	},
	"doubao-seedance-1-0-pro-fast-251015": {
		Name: "Seedance 1.0 Pro Fast", Resolutions: Resolutions, MinDuration: 2, MaxDuration: MaxDuration,
	},
	"doubao-seedance-1-5-pro-251215": {
		Name: "Seedance 1.5 Pro", Resolutions: Resolutions, MinDuration: 4, MaxDuration: MaxDuration, Audio: true,
	},
	"doubao-seedance-2-0-260128": {
		Name: "Seedance 2.0", Resolutions: Resolutions, MinDuration: 4, MaxDuration: MaxDuration, Audio: true,
		USDPerMillion: seedance20Prices,
	},
	"doubao-seedance-2-0-fast-260128": {
		Name: "Seedance 2.0 Fast", Resolutions: lowResolutions, MinDuration: 4, MaxDuration: MaxDuration, Audio: true,
		USDPerMillion: seedanceFastPrice,
	},
	"doubao-seedance-2-0-mini-260615": {
		Name: "Seedance 2.0 Mini", Resolutions: lowResolutions, MinDuration: 4, MaxDuration: MaxDuration, Audio: true,
		USDPerMillion: seedanceMiniPrice,
	},
	"doubao-seedance-2-5-260628": {
		Name: "Seedance 2.5", Resolutions: Resolutions, MinDuration: 4, MaxDuration: MaxDuration, Audio: true,
		USDPerMillion: seedance25Prices, FrameRatios: []string{"adaptive"},
	},
}

// CapabilitiesOf is what a model takes.
func CapabilitiesOf(model string) Capabilities {
	c, ok := models[model]
	if !ok {
		return Capabilities{
			Name: model, Resolutions: Resolutions, Ratios: Ratios, FrameRatios: Ratios, MinDuration: MinDuration,
			MaxDuration: MaxDuration, Audio: true, Seed: true, FirstFrame: true,
		}
	}

	c.Known, c.Ratios, c.Seed, c.FirstFrame = true, Ratios, true, true
	if c.FrameRatios == nil {
		c.FrameRatios = Ratios
	}

	return c
}

// refuse says why a request asks for what the model does not take; nil when it takes all of it.
func (c Capabilities) refuse(model string, req Request) error {
	var why string

	switch {
	case req.Resolution != "" && !slices.Contains(c.Resolutions, req.Resolution):
		why = fmt.Sprintf("makes %s, not %s", strings.Join(c.Resolutions, ", "), req.Resolution)
	case req.Ratio != "" && !slices.Contains(c.Ratios, req.Ratio):
		why = fmt.Sprintf("makes the ratios %s, not %s", strings.Join(c.Ratios, ", "), req.Ratio)
	case req.Duration != 0 && (req.Duration < c.MinDuration || req.Duration > c.MaxDuration):
		why = fmt.Sprintf("makes %d to %d seconds, not %d", c.MinDuration, c.MaxDuration, req.Duration)
	case req.Audio != nil && *req.Audio && !c.Audio:
		why = "makes no sound; ask without audio"
	case req.Seed != nil && !c.Seed:
		why = "takes no seed"
	case !c.FirstFrame && slices.ContainsFunc(req.Images, func(i Image) bool { return i.Role == RoleFirstFrame }):
		why = "does not start from an image"
	case req.Ratio != "" && !slices.Contains(c.FrameRatios, req.Ratio) && slices.ContainsFunc(req.Images, framed):
		why = fmt.Sprintf("keeps the first frame's ratio: ask %s, not %s", strings.Join(c.FrameRatios, ", "), req.Ratio)
	default:
		return nil
	}

	return fmt.Errorf("%w: %s (%s) %s", ErrInvalid, c.Name, model, why)
}

func framed(i Image) bool { return i.Role == RoleFirstFrame || i.Role == RoleLastFrame }
