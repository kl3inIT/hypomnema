package toolsmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// VideoCall reads the reference images a generate_video call names (issue #2474, row 4), as ImageCall reads the
// images to edit, and asks the control plane for the video. Its answer is the control plane's: the job's id; the
// video comes later, into the chat.
func (a *Agent) VideoCall(ctx context.Context, arguments json.RawMessage, path string) (any, error) {
	var in struct {
		Prompt     string `json:"prompt"`
		Duration   int    `json:"duration"`
		Resolution string `json:"resolution"`
		Ratio      string `json:"ratio"`
		Audio      *bool  `json:"audio"`
		Images     []struct {
			Path string `json:"path"`
			Role string `json:"role"`
		} `json:"images"`
	}

	if len(arguments) > 0 && json.Unmarshal(arguments, &in) != nil {
		return nil, errors.New("generate_video takes {prompt, duration, resolution, ratio, audio, images: [{path, role}]}")
	}

	if len(in.Images) > agenttool.MaxVideoImages {
		return nil, fmt.Errorf("at most %d images can be given", agenttool.MaxVideoImages)
	}

	call := agenttool.VideoCall{
		Prompt: in.Prompt, Duration: in.Duration, Resolution: in.Resolution, Ratio: in.Ratio, Audio: in.Audio,
	}
	sent := 0

	for _, named := range in.Images {
		img, err := readImage(named.Path)
		if err != nil {
			return nil, err
		}

		sent += base64.StdEncoding.EncodedLen(len(img.Data))
		call.Images = append(call.Images, agenttool.VideoImage{Role: named.Role, MIME: img.MIME, Data: img.Data})
	}

	if sent > agenttool.MaxCallBytes {
		return nil, fmt.Errorf("the images are too large together: at most %d MiB once encoded",
			agenttool.MaxCallBytes>>20)
	}

	args, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}

	return a.ToolCall(ctx, path, CallTimeout, agenttool.ToolGenerateVideo, args)
}
