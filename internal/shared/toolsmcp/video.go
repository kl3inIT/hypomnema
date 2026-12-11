package toolsmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// VideoCall reads the files a generate_video call names (issues #2474, row 4, and #2570), as ImageCall reads the
// images to edit, and asks the control plane for the video. Its answer is the control plane's: the job's id; the
// video comes later, into the chat. The control plane checks each file's kind and size against the mode and the
// model, and says why it refuses one.
func (a *Agent) VideoCall(ctx context.Context, arguments json.RawMessage, path string) (any, error) {
	var in struct {
		Prompt     string `json:"prompt"`
		Mode       string `json:"mode"`
		Duration   int    `json:"duration"`
		Resolution string `json:"resolution"`
		Ratio      string `json:"ratio"`
		Audio      *bool  `json:"audio"`
		Draft      bool   `json:"draft"`
		Inputs     []struct {
			Path    string  `json:"path"`
			Role    string  `json:"role"`
			Seconds float64 `json:"seconds"`
		} `json:"inputs"`
	}

	if len(arguments) > 0 && json.Unmarshal(arguments, &in) != nil {
		return nil, errors.New("generate_video takes {prompt, mode, duration, resolution, ratio, audio, draft, " +
			"inputs: [{path, role, seconds}]}")
	}

	if len(in.Inputs) > agenttool.MaxVideoInputs {
		return nil, fmt.Errorf("at most %d inputs can be given", agenttool.MaxVideoInputs)
	}

	call := agenttool.VideoCall{
		Prompt: in.Prompt, Mode: in.Mode, Duration: in.Duration, Resolution: in.Resolution, Ratio: in.Ratio,
		Audio: in.Audio, Draft: in.Draft,
	}
	sent := 0

	for _, named := range in.Inputs {
		kind, data, err := readInput(named.Path)
		if err != nil {
			return nil, err
		}

		sent += base64.StdEncoding.EncodedLen(len(data))
		if sent > agenttool.MaxCallBytes {
			return nil, fmt.Errorf("the inputs are too large together: at most %d MiB once encoded",
				agenttool.MaxCallBytes>>20)
		}

		call.Inputs = append(call.Inputs, agenttool.VideoInput{
			Role: named.Role, MIME: kind, Data: data, Seconds: named.Seconds,
		})
	}

	args, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}

	return a.ToolCall(ctx, path, CallTimeout, agenttool.ToolGenerateVideo, args)
}

// inputTypes are the media types of the files whose bytes are not sniffed, by their extension.
var inputTypes = map[string]string{
	".mov": "video/quicktime", ".mp4": "video/mp4", ".wav": "audio/wav", ".mp3": "audio/mpeg",
}

// readInput reads a file a video is made from, with its media type: what its bytes say, else its extension's, since
// a MOV is not sniffed.
func readInput(name string) (string, []byte, error) {
	info, err := os.Stat(name)

	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", nil, fmt.Errorf("file not found: %s", name)
	case err != nil:
		return "", nil, fmt.Errorf("reading %s: %w", name, err)
	case !info.Mode().IsRegular():
		return "", nil, fmt.Errorf("%s is not a file", name)
	case info.Size() > agenttool.MaxCallBytes/4*3:
		return "", nil, fmt.Errorf("%s is larger than %d MiB", name, agenttool.MaxCallBytes/4*3>>20)
	}

	data, err := os.ReadFile(name) //nolint:gosec // the agent names the file it wants sent
	if err != nil {
		return "", nil, fmt.Errorf("reading %s: %w", name, err)
	}

	kind := http.DetectContentType(data)
	if kind == "application/octet-stream" || strings.HasPrefix(kind, "text/") {
		if byName, ok := inputTypes[strings.ToLower(filepath.Ext(name))]; ok {
			kind = byName
		}
	}

	return strings.TrimSpace(strings.Split(kind, ";")[0]), data, nil
}
