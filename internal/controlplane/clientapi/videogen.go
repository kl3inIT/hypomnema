package clientapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

// Videos made from a prompt (issue #2474, rows 1, 2, 3, 5 and 9): any token asks for one and reads it, a Bot's
// above all, as an image is made (images.go); the owner switches the providers, orders them, sets each one's model
// and keeps its keys in the vault, as the audio providers' (audio.go). A key's value is never answered.

// VideoGenerator makes the videos (videogen.Service).
type VideoGenerator interface {
	Generate(ctx context.Context, req videogen.Request) (videogen.Job, error)
	Get(ctx context.Context, id string) (videogen.Job, error)
	List(ctx context.Context, after *videogen.Cursor, limit int) ([]videogen.Job, error)
	File(ctx context.Context, id, name string) (string, error)
	Chain(ctx context.Context) ([]videogen.Link, error)
}

// VideoProviderSettings changes what the owner sets for the video providers (modelgateway.Service).
type VideoProviderSettings interface {
	SetVideoProvider(ctx context.Context, provider string, on bool) error
	SetVideoModel(ctx context.Context, provider, model string) error
	SetVideoOrder(ctx context.Context, providers []string) error
}

// WithVideoGeneration gives the API the videos made from a prompt and the providers' settings.
func (s *Server) WithVideoGeneration(gen VideoGenerator, settings VideoProviderSettings) *Server {
	s.videoGen, s.videoGenSettings = gen, settings

	return s
}

var errNoVideoGeneration = fmt.Errorf("%w: this control plane makes no videos", orchestration.ErrUnavailable)

// maxVideoGenerationBody is a request's JSON: its reference images, base64, and its fields.
const maxVideoGenerationBody = videogen.MaxImages*(videogen.MaxImageBytes+2)/3*4 + 1<<20

func videoGenerationError(err error) error {
	switch {
	case errors.Is(err, videogen.ErrInvalid):
		return fmt.Errorf("%w: %w", orchestration.ErrInvalid, err)
	case errors.Is(err, videogen.ErrNotFound):
		return fmt.Errorf("%w: %w", orchestration.ErrNotFound, err)
	case errors.Is(err, videogen.ErrNotReady):
		return fmt.Errorf("%w: %w", orchestration.ErrConflict, err)
	case errors.Is(err, videogen.ErrUnavailable), errors.Is(err, videogen.ErrFailed):
		return fmt.Errorf("%w: %w", orchestration.ErrUnavailable, err)
	}

	return err
}

// askedBy is who asks: the Bot of a Bot's token, else the token's kind, such as owner.
func askedBy(ctx context.Context) string {
	tok := principal(ctx)
	if tok.Kind == bearertoken.Bot && tok.Bot != "" {
		return tok.Bot
	}

	if tok.Kind == "" {
		return string(bearertoken.Owner)
	}

	return string(tok.Kind)
}

// GenerateVideo asks for a video.
func (s *Server) GenerateVideo(ctx context.Context, req openapi.GenerateVideoRequestObject,
) (openapi.GenerateVideoResponseObject, error) {
	if s.videoGen == nil {
		return nil, errNoVideoGeneration
	}

	b := req.Body
	in := videogen.Request{
		Prompt: b.Prompt, Duration: val(b.Duration), Audio: b.Audio, Seed: b.Seed, By: askedBy(ctx),
		ChatID: chatOfCaller(ctx),
	}

	if b.Provider != nil {
		in.Provider = string(*b.Provider)
	}

	if b.Resolution != nil {
		in.Resolution = string(*b.Resolution)
	}

	if b.Ratio != nil {
		in.Ratio = string(*b.Ratio)
	}

	for _, img := range val(b.Images) {
		kind := val(img.MimeType)
		if kind == "" {
			kind = http.DetectContentType(img.Data)
		}

		in.Images = append(in.Images, videogen.Image{Role: string(img.Role), MIME: kind, Data: img.Data})
	}

	j, err := s.videoGen.Generate(ctx, in)
	if err != nil {
		return nil, videoGenerationError(err)
	}

	return openapi.GenerateVideo201JSONResponse(s.videoGenerationOf(ctx, j)), nil
}

// GetVideoGeneration answers a generated video.
func (s *Server) GetVideoGeneration(ctx context.Context, req openapi.GetVideoGenerationRequestObject,
) (openapi.GetVideoGenerationResponseObject, error) {
	if s.videoGen == nil {
		return nil, errNoVideoGeneration
	}

	j, err := s.videoGen.Get(ctx, req.GenerationId)
	if err != nil {
		return nil, videoGenerationError(err)
	}

	return openapi.GetVideoGeneration200JSONResponse(s.videoGenerationOf(ctx, j)), nil
}

// ReadVideoGenerationFile serves a generated video's MP4, with ranges.
func (s *Server) ReadVideoGenerationFile(ctx context.Context, req openapi.ReadVideoGenerationFileRequestObject,
) (openapi.ReadVideoGenerationFileResponseObject, error) {
	if s.videoGen == nil {
		return nil, errNoVideoGeneration
	}

	path, err := s.videoGen.File(ctx, req.GenerationId, "video.mp4")
	if err != nil {
		return nil, videoGenerationError(err)
	}

	return generatedVideoFile{path: path, rng: val(req.Params.Range), name: req.GenerationId + ".mp4"}, nil
}

type generatedVideoFile struct {
	path, rng, name string
}

func (f generatedVideoFile) VisitReadVideoGenerationFileResponse(w http.ResponseWriter) error {
	return serveFile(w, f.path, f.rng, "video/mp4", f.name)
}

// ReadVideoGenerationThumbnail serves a generated video's first frame.
func (s *Server) ReadVideoGenerationThumbnail(
	ctx context.Context, req openapi.ReadVideoGenerationThumbnailRequestObject,
) (openapi.ReadVideoGenerationThumbnailResponseObject, error) {
	if s.videoGen == nil {
		return nil, errNoVideoGeneration
	}

	path, err := s.videoGen.File(ctx, req.GenerationId, "thumbnail.jpg")
	if err != nil {
		return nil, videoGenerationError(err)
	}

	return generatedThumbnail{path: path}, nil
}

type generatedThumbnail struct{ path string }

func (t generatedThumbnail) VisitReadVideoGenerationThumbnailResponse(w http.ResponseWriter) error {
	return serveFile(w, t.path, "", "image/jpeg", "")
}

func (s *Server) requestedByName(ctx context.Context, by string) string {
	if by == "" || s.svc == nil {
		return by
	}

	if b, err := s.svc.GetBot(ctx, by); err == nil && b.Name != "" {
		return b.Name
	}

	return by
}

func (s *Server) videoGenerationOf(ctx context.Context, j videogen.Job) openapi.VideoGeneration {
	out := openapi.VideoGeneration{
		Id: j.ID, State: openapi.VideoGenerationState(j.State), Provider: openapi.VideoProvider(j.Provider),
		Model: j.Model, Prompt: j.Prompt, Audio: j.Params.Audio, TaskId: j.TaskID,
		RequestedBy: s.requestedByName(ctx, j.By),
		ChatId:      opt(j.ChatID), Error: opt(j.Error), PollFailures: j.PollFailures, ExpiresAt: j.ExpiresAt,
		Seed: j.Seed, CompletionTokens: j.CompletionTokens, VideoResolution: opt(j.Resolution),
		VideoRatio: opt(j.Ratio), FileBytes: j.FileBytes, Thumbnail: j.Thumbnail, CreatedAt: j.CreatedAt,
		UpdatedAt: j.UpdatedAt, FinishedAt: timePtr(j.FinishedAt), Resolution: opt(j.Params.Resolution),
		Ratio: opt(j.Params.Ratio), Images: make([]openapi.VideoGenerationImage, 0, len(j.Params.Images)),
	}

	if j.Params.Duration != 0 {
		out.Duration = ptr(j.Params.Duration)
	}

	out.RequestedSeed = j.Params.Seed

	if cost, ok := videogen.CapabilitiesOf(j.Model).Cost(cmp.Or(j.Resolution, j.Params.Resolution),
		j.CompletionTokens); ok {
		out.CostUsd = &cost
	}

	if j.Duration != 0 {
		out.VideoSeconds = ptr(j.Duration)
	}

	for _, img := range j.Params.Images {
		out.Images = append(out.Images, openapi.VideoGenerationImage{
			Role: openapi.VideoImageRole(img.Role), MimeType: img.MIME, Bytes: img.Bytes,
		})
	}

	return out
}

// GetVideoProviders answers the video providers.
func (s *Server) GetVideoProviders(ctx context.Context, _ openapi.GetVideoProvidersRequestObject,
) (openapi.GetVideoProvidersResponseObject, error) {
	out, err := s.videoProviders(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.GetVideoProviders200JSONResponse(out), nil
}

// SetVideoProvider switches a provider on or off and answers the providers.
func (s *Server) SetVideoProvider(ctx context.Context, req openapi.SetVideoProviderRequestObject,
) (openapi.SetVideoProviderResponseObject, error) {
	if s.videoGenSettings == nil {
		return nil, errNoVideoGeneration
	}

	if err := s.videoGenSettings.SetVideoProvider(ctx, string(req.Provider), req.Body.On); err != nil {
		return nil, gatewayKeyError(err)
	}

	out, err := s.videoProviders(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.SetVideoProvider200JSONResponse(out), nil
}

// SetVideoModel keeps the model a provider is asked with and answers the providers.
func (s *Server) SetVideoModel(ctx context.Context, req openapi.SetVideoModelRequestObject,
) (openapi.SetVideoModelResponseObject, error) {
	if s.videoGenSettings == nil {
		return nil, errNoVideoGeneration
	}

	if err := s.videoGenSettings.SetVideoModel(ctx, string(req.Provider), req.Body.Model); err != nil {
		return nil, gatewayKeyError(err)
	}

	out, err := s.videoProviders(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.SetVideoModel200JSONResponse(out), nil
}

// SetVideoOrder keeps the providers' order and answers them.
func (s *Server) SetVideoOrder(ctx context.Context, req openapi.SetVideoOrderRequestObject,
) (openapi.SetVideoOrderResponseObject, error) {
	if s.videoGenSettings == nil {
		return nil, errNoVideoGeneration
	}

	order := make([]string, 0, len(req.Body.Providers))
	for _, p := range req.Body.Providers {
		order = append(order, string(p))
	}

	if err := s.videoGenSettings.SetVideoOrder(ctx, order); err != nil {
		return nil, gatewayKeyError(err)
	}

	out, err := s.videoProviders(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.SetVideoOrder200JSONResponse(out), nil
}

// AddVideoKey keeps one more key of a provider in the vault, under the lowest free name, as AddAudioKey does. The
// key is not logged and is not in the answer.
func (s *Server) AddVideoKey(ctx context.Context, req openapi.AddVideoKeyRequestObject,
) (openapi.AddVideoKeyResponseObject, error) {
	key := strings.TrimSpace(val(req.Body.Key))

	switch {
	case s.videoGen == nil:
		return nil, errNoVideoGeneration
	case s.secrets == nil:
		return nil, errNoSecrets
	case key == "":
		return nil, fmt.Errorf("%w: the key is empty", orchestration.ErrInvalid)
	}

	secrets, err := s.secrets.List(ctx)
	if err != nil {
		return nil, err
	}

	taken := make([]string, 0, len(secrets))
	for _, i := range secrets {
		taken = append(taken, i.Name)
	}

	name := videogen.NextKeyName(string(req.Provider), taken)
	if _, err := s.secrets.Put(ctx, name, map[string]string{"value": key}); err != nil {
		return nil, err
	}

	out, err := s.videoProviders(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.AddVideoKey201JSONResponse{Name: name, Video: out}, nil
}

// RemoveVideoKey removes one of a provider's keys; a key that is not there is removed already.
func (s *Server) RemoveVideoKey(ctx context.Context, req openapi.RemoveVideoKeyRequestObject,
) (openapi.RemoveVideoKeyResponseObject, error) {
	switch provider, _, ok := videogen.ParseKeyName(req.Name); {
	case s.videoGen == nil:
		return nil, errNoVideoGeneration
	case s.secrets == nil:
		return nil, errNoSecrets
	case !ok || provider != string(req.Provider):
		return nil, fmt.Errorf("%w: %q is not a name of %s's keys", orchestration.ErrInvalid, req.Name, req.Provider)
	}

	if err := s.secrets.Delete(ctx, req.Name); err != nil && !errors.Is(err, orchestration.ErrNotFound) {
		return nil, err
	}

	out, err := s.videoProviders(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.RemoveVideoKey200JSONResponse(out), nil
}

// videoProviders are the providers in the owner's order, with their switches, models and keys.
func (s *Server) videoProviders(ctx context.Context) (openapi.VideoProviders, error) {
	if s.videoGen == nil {
		return openapi.VideoProviders{}, errNoVideoGeneration
	}

	links, err := s.videoGen.Chain(ctx)
	if err != nil {
		return openapi.VideoProviders{}, err
	}

	out := openapi.VideoProviders{Providers: make([]openapi.VideoProviderLink, 0, len(links))}

	for _, l := range links {
		link := openapi.VideoProviderLink{
			Provider: openapi.VideoProvider(l.Provider), On: l.On, Model: l.Model,
			DefaultModel: videogen.DefaultModel(l.Provider), Keys: make([]openapi.VideoKey, 0, len(l.Keys)),
			State: openapi.VideoProviderLinkStateReady, Capabilities: videoCapabilities(l.Model),
		}

		switch {
		case !l.On:
			link.State = openapi.VideoProviderLinkStateOff
		case len(l.Keys) == 0:
			link.State = openapi.VideoProviderLinkStateNotSetUp
		}

		for _, k := range l.Keys {
			link.Keys = append(link.Keys, openapi.VideoKey{Name: k.Name, LastUsedAt: timePtr(k.LastUsed)})
		}

		out.Providers = append(out.Providers, link)
	}

	return out, nil
}

// videoCapabilities is what a model takes, as the form shows it (issue #2505, row 2).
func videoCapabilities(model string) openapi.VideoModelCapabilities {
	c := videogen.CapabilitiesOf(model)
	out := openapi.VideoModelCapabilities{
		Name: c.Name, Known: c.Known, MinDuration: c.MinDuration, MaxDuration: c.MaxDuration, Audio: c.Audio,
		Seed: c.Seed, FirstFrame: c.FirstFrame, Resolutions: make([]openapi.VideoResolution, 0, len(c.Resolutions)),
		Ratios: make([]openapi.VideoRatio, 0, len(c.Ratios)), Prices: []openapi.VideoPrice{},
		FrameRatios: make([]openapi.VideoRatio, 0, len(c.FrameRatios)),
	}

	for _, r := range c.Resolutions {
		out.Resolutions = append(out.Resolutions, openapi.VideoResolution(r))

		if price, ok := c.USDPerMillion[r]; ok {
			out.Prices = append(out.Prices, openapi.VideoPrice{
				Resolution: openapi.VideoResolution(r), UsdPerMillionTokens: price,
			})
		}
	}

	for _, r := range c.Ratios {
		out.Ratios = append(out.Ratios, openapi.VideoRatio(r))
	}

	for _, r := range c.FrameRatios {
		out.FrameRatios = append(out.FrameRatios, openapi.VideoRatio(r))
	}

	return out
}
