package clientcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Videos made from a prompt (issue #2474, row 9), as images are made (image.go): `video generate` asks for one and
// answers at once with its id; with --wait, or --out, it waits until the video is done and saves it. The control
// plane follows the provider's task itself, so a video asked without --wait is read later with `video get`. The
// providers, their switches, order, model and keys are what `video providers` shows and changes (owner).

// videoWaitEvery is how often a video waited for is read again: the control plane asks the provider every 10 s.
const videoWaitEvery = 10 * time.Second

func videoGenerateFlags(fs *flag.FlagSet) {
	fs.Int("duration", 0, "the seconds, 2 to 12 (default: the model's)")
	fs.String("resolution", "", "480p, 720p or 1080p (default: the model's)")
	fs.String("ratio", "", "16:9, 9:16, 4:3, 3:4, 1:1, 21:9 or adaptive (default: the model's)")
	fs.String("audio", "", "on or off: whether it has a sound track (default: the model's)")
	fs.String("seed", "", "0 to 2147483647: the same seed and request make the same video (default: a random one)")
	fs.Var(&listFlag{}, "image", "a reference image, [role=]file, the role first_frame, last_frame or "+
		"reference_image; a single image without a role is the first frame; give it once an image (up to 9)")
	fs.String("provider", "", "ask only this provider: seedance (default: the first in the owner's order)")
	videoWaitFlags(fs)
}

func videoWaitFlags(fs *flag.FlagSet) {
	fs.Bool("wait", false, "wait until the video is done, then save it")
	fs.String("out", "", "the folder or the file to save the video in, which waits for it (default: <id>.mp4 here)")
	jsonFlag(fs)
}

// videoImages reads --image: each [role=]file.
func videoImages(fs *flag.FlagSet) ([]openapi.VideoImageInput, error) {
	given, _ := fs.Lookup("image").Value.(*listFlag)
	if given == nil {
		return nil, nil
	}

	roles := []string{
		string(openapi.FirstFrame), string(openapi.LastFrame), string(openapi.ReferenceImage),
	}
	out := make([]openapi.VideoImageInput, 0, len(*given))

	for _, v := range *given {
		role, path, named := strings.Cut(v, "=")
		if !named || !slices.Contains(roles, role) {
			role, path = "", v
		}

		if role == "" && len(*given) > 1 {
			return nil, fmt.Errorf("%w: with several images, each names its role: --image %s=%s", ErrUsage,
				openapi.FirstFrame, v)
		}

		if role == "" {
			role = string(openapi.FirstFrame)
		}

		data, err := os.ReadFile(path) //nolint:gosec // the caller names the image it wants sent
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", path, err)
		}

		mime := http.DetectContentType(data)
		out = append(out, openapi.VideoImageInput{Data: data, MimeType: &mime, Role: openapi.VideoImageRole(role)})
	}

	return out, nil
}

func videoGenerate(ctx context.Context, e *env, fs *flag.FlagSet) error {
	audio, err := optionalOnOff(fs, "audio")
	if err != nil {
		return err
	}

	images, err := videoImages(fs)
	if err != nil {
		return err
	}

	body := openapi.VideoGenerationRequest{Prompt: strings.Join(fs.Args(), " "), Audio: audio}

	if v := str(fs, "seed"); v != "" {
		seed, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: --seed is a whole number, 0 to 2147483647", ErrUsage)
		}

		body.Seed = &seed
	}

	if d := number(fs, "duration"); d != 0 {
		body.Duration = &d
	}

	if r := str(fs, "resolution"); r != "" {
		res := openapi.VideoResolution(r)
		body.Resolution = &res
	}

	if r := str(fs, "ratio"); r != "" {
		ratio := openapi.VideoRatio(r)
		body.Ratio = &ratio
	}

	if p := str(fs, "provider"); p != "" {
		provider := openapi.VideoProvider(p)
		body.Provider = &provider
	}

	if len(images) > 0 {
		body.Images = &images
	}

	resp, err := e.api.GenerateVideoWithResponse(ctx, body)
	if err != nil {
		return fmt.Errorf("asking for the video: %w", err)
	}

	if resp.JSON201 == nil {
		return apiError("asking for the video", resp.StatusCode(), resp.JSONDefault)
	}

	return e.followVideo(ctx, fs, resp.JSON201)
}

func videoGet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	g, err := e.videoGeneration(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	return e.followVideo(ctx, fs, g)
}

func (e *env) videoGeneration(ctx context.Context, id string) (*openapi.VideoGeneration, error) {
	resp, err := e.api.GetVideoGenerationWithResponse(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading video %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return nil, apiError("reading video "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return resp.JSON200, nil
}

func videoDone(g *openapi.VideoGeneration) bool {
	return g.State == openapi.VideoGenerationStateSucceeded || g.State == openapi.VideoGenerationStateFailed
}

// followVideo prints a video's state, or with --wait or --out waits until it is done and saves it.
func (e *env) followVideo(ctx context.Context, fs *flag.FlagSet, g *openapi.VideoGeneration) error {
	out := str(fs, "out")
	if !boolean(fs, "wait") && out == "" {
		return e.print(fs, g, func() { e.printVideoGeneration(g) })
	}

	for first := true; !videoDone(g); first = false {
		if !first {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(videoWaitEvery):
			}
		}

		var err error
		if g, err = e.videoGeneration(ctx, g.Id); err != nil {
			return err
		}
	}

	if g.State == openapi.VideoGenerationStateFailed {
		return fmt.Errorf("video %s failed: %s", g.Id, val(g.Error))
	}

	path, n, err := e.saveVideo(ctx, g.Id, out)
	if err != nil {
		return err
	}

	saved := struct {
		*openapi.VideoGeneration

		Path string `json:"path"`
	}{g, path}

	return e.print(fs, saved, func() {
		e.printf("%s\n", path)
		e.printf("Made by %s with %s: %s, %s (%s, %d tokens).\n", g.Provider, g.Model, videoShape(g), size(n),
			g.Id, g.CompletionTokens)
	})
}

func (e *env) printVideoGeneration(g *openapi.VideoGeneration) {
	line := fmt.Sprintf("%s\t%s\t%s\t%s", g.Id, g.State, g.Provider, g.Model)

	switch {
	case g.State == openapi.VideoGenerationStateSucceeded:
		line += "\t" + videoShape(g)
	case val(g.Error) != "":
		line += "\t" + val(g.Error)
	}

	e.printf("%s\n", line)

	if !videoDone(g) {
		e.printf("The control plane follows it; save it once done with: hypomnema video get %s --wait\n", g.Id)
	}
}

// videoShape is a done video's length, resolution and ratio, as the provider made it.
func videoShape(g *openapi.VideoGeneration) string {
	var parts []string

	if s := val(g.VideoSeconds); s != 0 {
		parts = append(parts, fmt.Sprintf("%d s", s))
	}

	for _, p := range []string{val(g.VideoResolution), val(g.VideoRatio)} {
		if p != "" {
			parts = append(parts, p)
		}
	}

	return strings.Join(parts, " ")
}

// saveVideo writes a done video to out: a folder (it exists, or ends with a separator), a file, or empty for
// <id>.mp4 here. A file already there is not replaced.
func (e *env) saveVideo(ctx context.Context, id, out string) (string, int64, error) {
	name := out

	info, err := os.Stat(out)
	if out == "" || strings.HasSuffix(out, "/") || strings.HasSuffix(out, string(os.PathSeparator)) ||
		(err == nil && info.IsDir()) {
		name = filepath.Join(out, id+".mp4")
	}

	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return "", 0, fmt.Errorf("making %s: %w", filepath.Dir(name), err)
	}

	resp, err := e.api.ReadVideoGenerationFile(ctx, id, &openapi.ReadVideoGenerationFileParams{})
	if err != nil {
		return "", 0, fmt.Errorf("downloading %s: %w", id, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read only

	if resp.StatusCode != http.StatusOK {
		said, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))

		return "", 0, fmt.Errorf("downloading %s: HTTP %d: %s", id, resp.StatusCode, said)
	}

	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the caller's own path
	if errors.Is(err, fs.ErrExist) {
		return "", 0, fmt.Errorf("%s is already there and is not replaced; give another name with --out", name)
	}

	if err != nil {
		return "", 0, fmt.Errorf("saving %s: %w", name, err)
	}

	n, err := io.Copy(f, resp.Body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		_ = os.Remove(name)

		return "", 0, fmt.Errorf("saving %s: %w", name, err)
	}

	path, err := filepath.Abs(name)
	if err != nil {
		return name, n, nil
	}

	return path, n, nil
}

func videoProviders(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.GetVideoProvidersWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("reading the video providers: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("reading the video providers", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printVideoProviders(resp.JSON200) })
}

// printVideoProviders prints a line a provider, in order: its turn, name, state, model and keys.
func (e *env) printVideoProviders(v *openapi.VideoProviders) {
	for i, p := range v.Providers {
		keys := make([]string, 0, len(p.Keys))
		for _, k := range p.Keys {
			keys = append(keys, k.Name)
		}

		listed := "no key"
		if len(keys) > 0 {
			listed = "keys " + strings.Join(keys, ", ")
		}

		e.printf("%d\t%s\t%s\t%s\t%s\n", i+1, p.Provider, strings.ReplaceAll(string(p.State), "_", " "), p.Model,
			listed)
	}
}

func videoProvidersSet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	provider, state := fs.Arg(0), fs.Arg(1)
	if state != "on" && state != "off" {
		return fmt.Errorf("%w: video providers set <provider> on|off", ErrUsage)
	}

	resp, err := e.api.SetVideoProviderWithResponse(ctx, openapi.VideoProvider(provider),
		openapi.VideoProviderChange{On: state == "on"})
	if err != nil {
		return fmt.Errorf("changing %s: %w", provider, err)
	}

	if resp.JSON200 == nil {
		return apiError("changing "+provider, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printf("video provider %s is %s\n", provider, state) })
}

func videoModel(ctx context.Context, e *env, fs *flag.FlagSet) error {
	provider, model := fs.Arg(0), fs.Arg(1)

	resp, err := e.api.SetVideoModelWithResponse(ctx, openapi.VideoProvider(provider),
		openapi.VideoModelChoice{Model: model})
	if err != nil {
		return fmt.Errorf("setting %s's model: %w", provider, err)
	}

	if resp.JSON200 == nil {
		return apiError("setting "+provider+"'s model", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printVideoProviders(resp.JSON200) })
}

func videoOrder(ctx context.Context, e *env, fs *flag.FlagSet) error {
	var body openapi.VideoOrder
	for _, p := range fs.Args() {
		body.Providers = append(body.Providers, openapi.VideoProvider(p))
	}

	resp, err := e.api.SetVideoOrderWithResponse(ctx, body)
	if err != nil {
		return fmt.Errorf("ordering the video providers: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("ordering the video providers", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printVideoProviders(resp.JSON200) })
}

func videoKeysAdd(ctx context.Context, e *env, fs *flag.FlagSet) error {
	provider := fs.Arg(0)

	file := str(fs, "key-file")
	if file == "" {
		return errors.New("pass --key-file with the file holding the key, or - to read it from standard input")
	}

	key, err := e.read(file)
	if err != nil {
		return err
	}

	key = strings.TrimSpace(key)

	resp, err := e.api.AddVideoKeyWithResponse(ctx, openapi.VideoProvider(provider), openapi.VideoNewKey{Key: &key})
	if err != nil {
		return fmt.Errorf("keeping %s's key: %w", provider, err)
	}

	if resp.JSON201 == nil {
		return apiError("keeping "+provider+"'s key", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON201, func() {
		e.printf("%s's key is kept in the vault as %s\n", provider, resp.JSON201.Name)
	})
}

func videoKeysRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	provider, name := fs.Arg(0), fs.Arg(1)

	resp, err := e.api.RemoveVideoKeyWithResponse(ctx, openapi.VideoProvider(provider), name)
	if err != nil {
		return fmt.Errorf("removing %s: %w", name, err)
	}

	if resp.JSON200 == nil {
		return apiError("removing "+name, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printf("%s was removed from the vault\n", name) })
}

func videoCommands() []command {
	return []command{
		{
			name: "video generate", args: "<prompt>", min: 1, max: -1, long: true,
			summary: "ask a provider for a video made from a prompt; with --wait or --out, save it once done",
			flags:   videoGenerateFlags, run: videoGenerate,
		},
		{
			name: "video get", args: "<id>", min: 1, max: 1, long: true,
			summary: "a video asked for, and what the provider made; with --wait or --out, save it once done",
			flags:   videoWaitFlags, run: videoGet,
		},
		{
			name:    "video providers",
			summary: "the video providers in the order a request asks them, with each one's state, model and keys",
			flags:   jsonFlag, run: videoProviders,
		},
		{
			name: "video providers set", args: "<provider> on|off", min: 2, max: 2,
			summary: "switch a video provider on or off (owner)", flags: jsonFlag, run: videoProvidersSet,
		},
		{
			name: "video model", args: "<provider> <model>", min: 2, max: 2,
			summary: "the model a video provider is asked with: a model's name or an Ark endpoint id ep-…; " +
				`"" for its default (owner)`,
			flags: jsonFlag, run: videoModel,
		},
		{
			name: "video order", args: "<provider>...", min: 1, max: -1,
			summary: "the order a request asks the video providers in, each named once (owner)",
			flags:   jsonFlag, run: videoOrder,
		},
		{
			name: "video keys add", args: "<provider>", min: 1, max: 1,
			summary: "keep one more API key of a video provider in the vault (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("key-file", "", "the file holding the key, or - for standard input")
				jsonFlag(fs)
			},
			run: videoKeysAdd,
		},
		{
			name: "video keys rm", args: "<provider> <name>", min: 2, max: 2,
			summary: "remove one of a video provider's keys from the vault, by its name (owner)",
			flags:   jsonFlag, run: videoKeysRemove,
		},
	}
}
