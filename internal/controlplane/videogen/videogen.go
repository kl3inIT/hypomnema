// Package videogen makes videos from a prompt through a video provider (issue #2474, rows 1, 2, 3, 5 and 8): one
// provider today, Seedance on Volcengine Ark. A request is sent to the provider at once and kept as a durable row,
// as new-api keeps a task (model/task.go); a poller on the control plane asks the provider for each open task every
// 10 seconds until it ends (poller.go). A video that succeeds is downloaded at once, since the provider's link
// expires after 24 hours, to generated-videos/<id>/video.mp4 beside the database, with a thumbnail made by ffmpeg.
// Each request ends in one ledger row, video/<model>, with the tokens the provider reports, unpriced.
package videogen

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videos/compose"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videos/ffmpeg"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

// ProviderSeedance is ByteDance's Seedance, asked through Volcengine Ark.
const ProviderSeedance = "seedance"

// Providers are the video providers in their default order.
func Providers() []string { return []string{ProviderSeedance} }

// DefaultModel is the model a provider is asked with when the owner set none: Seedance 2.5, as LiteLLM lists it
// (model_prices_and_context_window.json, volcengine/doubao-seedance-2-5-260628).
func DefaultModel(provider string) string {
	if provider == ProviderSeedance {
		return "doubao-seedance-2-5-260628"
	}

	return ""
}

// The states of a request (new-api model/task.go:38-44, reduced to what a caller tells apart).
const (
	Queued    = "queued"
	Running   = "running"
	Succeeded = "succeeded"
	Failed    = "failed"
)

// The roles an input plays (Ark's content[].role; BeyondPilot#1156, SeedanceInputRole.java).
const (
	RoleFirstFrame     = "first_frame"
	RoleLastFrame      = "last_frame"
	RoleReferenceImage = "reference_image"
	RoleReferenceVideo = "reference_video"
	RoleReferenceAudio = "reference_audio"
)

// Roles are the roles an input may play.
func Roles() []string {
	return []string{RoleFirstFrame, RoleLastFrame, RoleReferenceImage, RoleReferenceVideo, RoleReferenceAudio}
}

// reference says an input is a reference, sent as an address Ark fetches rather than inline: Ark takes a video only
// so ("视频 URL、素材 ID"), and many inline images timed out (probe row 17; BeyondPilot#1156, design decision 3).
func reference(role string) bool {
	return role == RoleReferenceImage || role == RoleReferenceVideo || role == RoleReferenceAudio
}

// The media types each kind of input is taken in (BeyondPilot#1156, SeedanceInputRole.mediaTypes), by Ark's
// "jpeg、png、webp…", "mp4、mov" and "wav、mp3".
var (
	imageTypes = []string{"image/png", "image/jpeg", "image/webp"}
	videoTypes = []string{"video/mp4", "video/quicktime"}
	audioTypes = []string{"audio/wav", "audio/x-wav", "audio/wave", "audio/mpeg"}
)

// typesOf are the media types of a role and the most bytes one input of it takes.
func typesOf(role string) ([]string, int) {
	switch role {
	case RoleReferenceVideo:
		return videoTypes, MaxVideoBytes
	case RoleReferenceAudio:
		return audioTypes, MaxAudioBytes
	}

	return imageTypes, MaxImageBytes
}

// Limits.
const (
	// MaxPrompt bounds a prompt.
	MaxPrompt = 4000
	// MinDuration and MaxDuration bound the seconds asked for of any model, the shortest of Seedance 1.0 to the
	// longest of 2.5 (capabilities.go); AutoDuration, -1, is the model's choice.
	MinDuration = 2
	MaxDuration = 30
	// MaxInputs bounds the inputs: Seedance 2.5's 30 images, 10 videos and 10 sounds.
	MaxInputs = 50
	// MaxImageBytes bounds an image: Ark takes one under 30 MB and a body of 64 MB, so two frames of 20 MB, sent
	// inline, are 54 MB in Base64 (BeyondPilot#1156, design decision 2). MaxVideoBytes and MaxAudioBytes are Ark's
	// "单个视频不超过 200 MB" and "单段音频不超过 15 MB".
	MaxImageBytes = 20 << 20
	MaxVideoBytes = 200 << 20
	MaxAudioBytes = 15 << 20
	// MaxInputsBytes bounds the inputs of one request together, which arrive in one JSON body: ours, as a 30 s
	// 1080p reference video is tens of megabytes.
	MaxInputsBytes = 256 << 20
	// draftLife is how long Ark keeps a draft a final is made from ("有效期为 14 天").
	draftLife = 14 * 24 * time.Hour
	// MaxModel bounds a model's name or endpoint id.
	MaxModel = 100
	// MaxSeed bounds a seed: Ark takes 0 to 2^31-1, and -1 for a random one, which is a request without a seed
	// (ComfyUI comfy_api_nodes/apis/bytedance.py:124).
	MaxSeed = 1<<31 - 1
	// maxVideoBytes bounds a downloaded video: a 12 s 1080p clip is tens of megabytes.
	maxVideoBytes = 512 << 20
	// defaultExpiresAfter is how long Ark keeps a task running when the request names none (Ark's
	// execution_expires_after, 172800 s).
	defaultExpiresAfter = 48 * time.Hour

	videoFile = "video.mp4"
	thumbFile = "thumbnail.jpg"
)

// Resolutions and Ratios are what Ark takes (bifrost core/providers/byteplus/types.go:105-106; litellm
// volcengine/videos/transformation.py _RATIO_SET).
var (
	Resolutions = []string{"480p", "720p", "1080p", "4k"}
	Ratios      = []string{"16:9", "9:16", "4:3", "3:4", "1:1", "21:9", "adaptive"}
)

// Errors.
var (
	ErrInvalid  = errors.New("invalid video request")
	ErrNotFound = errors.New("no such generated video")
	// ErrUnavailable is no provider to ask: each is off, or has no key.
	ErrUnavailable = errors.New("no video provider can be asked")
	// ErrFailed is a request every key of the provider refused.
	ErrFailed = errors.New("the video provider refused the request")
	// ErrNotReady is a file asked for before the video is done.
	ErrNotReady = errors.New("the video is not done")
	// ErrRunning is a cancel of a task Ark runs already: it deletes one only while queued (probe row 18, 409
	// InvalidAction.RunningTaskDeletion).
	ErrRunning = errors.New("the video is being made and can no longer be canceled")
)

// Settings are what the owner set for the video providers.
type Settings struct {
	// Off are the providers switched off.
	Off []string
	// Order is the owner's order; a provider left out comes after, in the default order.
	Order []string
	// Models are the model each provider is asked with, a model's name or an Ark endpoint id (ep-…); a provider not
	// named is asked with DefaultModel.
	Models map[string]string
}

// Model is the model a provider is asked with.
func (set Settings) Model(provider string) string {
	return cmp.Or(set.Models[provider], DefaultModel(provider))
}

// Ordered is every provider in the owner's order.
func (set Settings) Ordered() []string {
	var out []string

	for _, p := range append(slices.Clone(set.Order), Providers()...) {
		if slices.Contains(Providers(), p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}

	return out
}

// CheckModel checks a model the owner sets: a model's name or an endpoint id, without spaces.
func CheckModel(model string) error {
	if len(model) > MaxModel || strings.ContainsFunc(model, func(r rune) bool { return r <= ' ' }) {
		return fmt.Errorf("%w: a model is a name or an endpoint id (ep-…) of at most %d characters, without spaces",
			ErrInvalid, MaxModel)
	}

	return nil
}

// Input is a file a video is made from: a frame, or a reference image, video or sound.
type Input struct {
	Role string
	MIME string
	Data []byte
	// Seconds is a video's or a sound's length as the caller read it; 0: not given, and Ark checks it.
	Seconds float64
}

// Request asks for a video.
type Request struct {
	Prompt string
	// Provider, when set, is the only provider asked.
	Provider string
	// Mode is what the video starts from (Modes); empty: read from the inputs' roles.
	Mode string
	// Duration is the seconds asked for; 0: the model's default; AutoDuration: the model's choice.
	Duration   int
	Resolution string
	Ratio      string
	// Audio asks for a sound track; nil: the model's default.
	Audio *bool
	// Seed makes the same request make the same video; nil: a random one.
	Seed *int64
	// Draft asks for a 480p draft a final is made from.
	Draft bool
	// Task is what the references mode does with its inputs (Tasks); empty: Ark tells it from the inputs and prompt.
	Task   string
	Inputs []Input
	// By is who asks: "owner", or a Bot's id; ChatID the chat that asks, empty for none.
	By     string
	ChatID string
}

// Params are a request's parameters as the row keeps them: the inputs by their role and size; their files are kept
// beside the video (inputs/<position>) when Kept says so, which a request before issue #2570 has not.
type Params struct {
	Mode       string       `json:"mode,omitempty"`
	Duration   int          `json:"duration,omitempty"`
	Resolution string       `json:"resolution,omitempty"`
	Ratio      string       `json:"ratio,omitempty"`
	Audio      *bool        `json:"audio,omitempty"`
	Seed       *int64       `json:"seed,omitempty"`
	Draft      bool         `json:"draft,omitempty"`
	DraftOf    string       `json:"draft_of,omitempty"`
	Task       string       `json:"task,omitempty"`
	Inputs     []InputParam `json:"inputs,omitempty"`
	Kept       bool         `json:"kept,omitempty"`
	// Images are the inputs of a request before issue #2570, read into Inputs.
	Images []InputParam `json:"images,omitempty"`
}

// InputParam is an input as the row keeps it.
type InputParam struct {
	Role    string  `json:"role"`
	MIME    string  `json:"mime"`
	Bytes   int     `json:"bytes"`
	Seconds float64 `json:"seconds,omitempty"`
}

// Job is a request and what came of it.
type Job struct {
	ID       string
	State    string
	Provider string
	Model    string
	Prompt   string
	Params   Params
	// TaskID is the provider's task.
	TaskID string
	By     string
	ChatID string
	// Error is why it failed, or the last poll's failure while it is open.
	Error string
	// PollFailures are the polls that failed in a row.
	PollFailures int
	ExpiresAt    time.Time
	// What the provider answered for a video that succeeded.
	Seed             *int64
	CompletionTokens int64
	Duration         int
	Resolution       string
	Ratio            string
	FileBytes        int64
	Thumbnail        bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
	FinishedAt       time.Time
	// ArkModel is the model Ark named on the task.
	ArkModel string
	// Repeat says Generate answered with an open job of the same chat that asks for the same, rather than a new one.
	Repeat bool

	keyName string
}

// Done says whether the job has ended.
func (j Job) Done() bool { return j.State == Succeeded || j.State == Failed }

// Usage is a request's ledger row.
type Usage struct {
	KeyID    string
	Provider string
	Model    string
	// CompletionTokens are what the provider bills (bifrost core/providers/byteplus/videos.go:220).
	CompletionTokens int64
	// Error is why it failed; empty when it succeeded.
	Error    string
	Duration time.Duration
}

// Ledger records a request on the gateway key of the chat that asked.
type Ledger interface {
	// KeyOf is the gateway key of a chat's running pi, when it has one.
	KeyOf(ctx context.Context, chatID string) (string, bool)
	Record(ctx context.Context, u Usage) error
}

// Config is what the Service needs.
type Config struct {
	DB *sql.DB
	// Dir is the videos' folder, generated-videos/ beside the database.
	Dir string
	// Keys gives the owner's keys, read at each call. nil: none.
	Keys func(ctx context.Context) ([]Key, error)
	// Settings gives what the owner set, read at each call. nil: every provider on, with its default model.
	Settings func(ctx context.Context) (Settings, error)
	// Ledger records each request when it ends; nil: none.
	Ledger Ledger
	// Tools gives the installed ffmpeg, for the thumbnail; nil: no thumbnail.
	Tools func(ctx context.Context) (ffmpeg.Tools, error)
	// Thumbnail writes a video's first frame as a JPEG; nil: package compose.
	Thumbnail func(ctx context.Context, tools ffmpeg.Tools, video, out string) error
	// ArkURL is Ark's API; empty: Beijing's.
	ArkURL string
	// PublicURL is the control plane's https address, where Ark fetches reference media (MediaPath); empty: none,
	// and reference media are refused.
	PublicURL string
	// PollEvery is how often the open tasks are asked; zero: every 10 seconds.
	PollEvery time.Duration
	// MaxPollFailures is how many polls may fail in a row before the job fails; zero: 20.
	MaxPollFailures int
	// Client asks the provider and downloads the videos; nil: one of its own.
	Client *http.Client
	// OnDone is called once a job has ended, succeeded or failed, once per job: only the poll whose write ended it
	// calls it. nil: none.
	OnDone func(ctx context.Context, j Job)
	Clock  platform.Clock
	Logger *slog.Logger
}

// The poller's defaults: every 10 s (issue #2474, row 3; openclaw's byteplus provider polls every 5 s), and 20 failed
// polls in a row (new-api's TASK_POLL_MAX_FAILURES, constant/env.go:26).
const (
	pollEvery       = 10 * time.Second
	maxPollFailures = 20
	arkURL          = "https://ark.cn-beijing.volces.com/api/v3"
	// requestTimeout bounds one call to Ark; downloadTimeout one download.
	requestTimeout  = time.Minute
	downloadTimeout = 10 * time.Minute
)

// Service makes the videos.
type Service struct {
	cfg  Config
	db   *sql.DB
	wake chan struct{}

	mu sync.Mutex
	// lastUsed is when each key was last asked, by its name, for least recently used first.
	lastUsed map[string]time.Time
	// asking holds a chat's request from its lookup to its row, so that the same request at once asks Ark once.
	asking map[string]*requestLock
}

type requestLock struct {
	sem     chan struct{}
	holders int
}

// New returns a Service.
func New(cfg Config) (*Service, error) {
	if cfg.ArkURL == "" {
		cfg.ArkURL = arkURL
	}

	cfg.ArkURL = strings.TrimRight(cfg.ArkURL, "/")

	if cfg.PollEvery <= 0 {
		cfg.PollEvery = pollEvery
	}

	if cfg.MaxPollFailures <= 0 {
		cfg.MaxPollFailures = maxPollFailures
	}

	if cfg.Thumbnail == nil {
		cfg.Thumbnail = func(ctx context.Context, tools ffmpeg.Tools, video, out string) error {
			return compose.Thumbnail(ctx, tools, video, out, 0)
		}
	}

	if cfg.Client == nil {
		//nolint:forcetypeassert // the standard library's own type
		cfg.Client = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	}

	if cfg.Clock == nil {
		cfg.Clock = platform.SystemClock{}
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("making the generated videos' folder: %w", err)
	}

	return &Service{cfg: cfg, db: cfg.DB, wake: make(chan struct{}, 1), lastUsed: map[string]time.Time{},
		asking: map[string]*requestLock{}}, nil
}

func (s *Service) settings(ctx context.Context) (Settings, error) {
	if s.cfg.Settings == nil {
		return Settings{}, nil
	}

	set, err := s.cfg.Settings(ctx)
	if err != nil {
		return Settings{}, fmt.Errorf("reading the video providers' settings: %w", err)
	}

	return set, nil
}

// check checks a request without asking anyone, and sets its mode.
func check(req Request) (Request, error) {
	req.Prompt = strings.TrimSpace(req.Prompt)
	req.Provider = strings.ToLower(strings.TrimSpace(req.Provider))
	req.Resolution = strings.ToLower(strings.TrimSpace(req.Resolution))
	req.Ratio = strings.TrimSpace(req.Ratio)
	req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
	req.Task = strings.ToLower(strings.TrimSpace(req.Task))

	switch {
	case req.Prompt == "":
		return req, fmt.Errorf("%w: the prompt is empty", ErrInvalid)
	case utf8.RuneCountInString(req.Prompt) > MaxPrompt:
		return req, fmt.Errorf("%w: a prompt is at most %d characters", ErrInvalid, MaxPrompt)
	case req.Provider != "" && !slices.Contains(Providers(), req.Provider):
		return req, fmt.Errorf("%w: the provider is one of %s", ErrInvalid, strings.Join(Providers(), ", "))
	case req.Duration != 0 && req.Duration != AutoDuration && (req.Duration < MinDuration || req.Duration > MaxDuration):
		return req, refused(RefusedDuration, "a duration is %d to %d seconds, or %d for the model's choice, not %d",
			MinDuration, MaxDuration, AutoDuration, req.Duration)
	case req.Resolution != "" && !slices.Contains(Resolutions, req.Resolution):
		return req, fmt.Errorf("%w: the resolution is %s", ErrInvalid, strings.Join(Resolutions, ", "))
	case req.Ratio != "" && !slices.Contains(Ratios, req.Ratio):
		return req, fmt.Errorf("%w: the ratio is %s", ErrInvalid, strings.Join(Ratios, ", "))
	case req.Seed != nil && (*req.Seed < 0 || *req.Seed > MaxSeed):
		return req, fmt.Errorf("%w: a seed is 0 to %d; leave it out for a random one", ErrInvalid, MaxSeed)
	case req.Task != "" && !slices.Contains(Tasks(), req.Task):
		return req, fmt.Errorf("%w: the task is %s", ErrInvalid, strings.Join(Tasks(), ", "))
	case len(req.Inputs) > MaxInputs:
		return req, fmt.Errorf("%w: at most %d inputs", ErrInvalid, MaxInputs)
	case req.By == "":
		return req, fmt.Errorf("%w: a request needs who asks", ErrInvalid)
	}

	total := 0

	for i := range req.Inputs {
		in := &req.Inputs[i]
		in.MIME = strings.ToLower(strings.TrimSpace(strings.Split(in.MIME, ";")[0]))
		types, most := typesOf(in.Role)

		switch {
		case !slices.Contains(Roles(), in.Role):
			return req, fmt.Errorf("%w: input %d: the role is %s", ErrInvalid, i+1, strings.Join(Roles(), ", "))
		case len(in.Data) == 0:
			return req, fmt.Errorf("%w: input %d is empty", ErrInvalid, i+1)
		case !slices.Contains(types, in.MIME):
			return req, refused(RefusedInputType, "input %d, a %s, is %q", i+1, in.Role, in.MIME)
		case len(in.Data) > most:
			return req, refused(RefusedInputTooLarge, "input %d, a %s, is %s; up to %s", i+1, in.Role,
				megabytes(len(in.Data)), megabytes(most))
		case in.Seconds < 0 || (in.Seconds > 0 && in.Role != RoleReferenceVideo && in.Role != RoleReferenceAudio):
			return req, fmt.Errorf("%w: input %d: only a video or a sound has seconds, more than 0", ErrInvalid, i+1)
		}

		total += len(in.Data)
	}

	if total > MaxInputsBytes {
		return req, refused(RefusedInputTooLarge, "the inputs are %s together; up to %s", megabytes(total),
			megabytes(MaxInputsBytes))
	}

	mode, err := modeOf(req.Mode, req.Inputs)
	req.Mode = mode

	if err != nil {
		return req, err
	}

	return withTask(req)
}

// withTask checks a references task and fills what Ark wants of it when the request left it out: an edit keeps
// its video's ratio and length (ratio adaptive, duration -1), an extend its video's ratio (Ark's create-task
// reference, omni_reference_task_type; ComfyUI comfy_api_nodes/nodes_bytedance.py _seedance2_build_request).
func withTask(req Request) (Request, error) {
	switch {
	case req.Task == "":
		return req, nil
	case req.Mode != ModeReferences:
		return req, refused(RefusedTask, "the %s mode has no task; only references do", req.Mode)
	case req.Task != TaskReference && !slices.ContainsFunc(req.Inputs, func(in Input) bool {
		return in.Role == RoleReferenceVideo
	}):
		return req, refused(RefusedTask, "an %s takes the reference video it changes", req.Task)
	}

	if req.Task == TaskEdit || req.Task == TaskExtend {
		req.Ratio = cmp.Or(req.Ratio, "adaptive")
	}

	if req.Task == TaskEdit && req.Duration == 0 {
		req.Duration = AutoDuration
	}

	return req, nil
}

func megabytes(n int) string { return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB" }

// modeOf checks that the inputs fit the mode, read from their roles when none is asked: no input is text, a frame
// a first-frame mode, a reference the references mode. An input of another mode is refused, never dropped (probe
// row 7: a first frame with a reference image, 400).
func modeOf(mode string, inputs []Input) (string, error) {
	count := map[string]int{}
	for _, in := range inputs {
		count[in.Role]++
	}

	if mode == "" {
		mode = inferMode(count)
	}

	if !slices.Contains(Modes(), mode) {
		return mode, fmt.Errorf("%w: the mode is %s", ErrInvalid, strings.Join(Modes(), ", "))
	}

	for i, in := range inputs {
		if !slices.Contains(ModeRoles(mode), in.Role) {
			return mode, refused(RefusedModeInputs, "the %s mode takes no %s (input %d)", mode, in.Role, i+1)
		}
	}

	switch {
	case mode == ModeFirstFrame && count[RoleFirstFrame] != 1:
		return mode, refused(RefusedModeInputs, "a first frame is one image, not %d", count[RoleFirstFrame])
	case mode == ModeFirstLastFrame && (count[RoleFirstFrame] != 1 || count[RoleLastFrame] != 1):
		return mode, refused(RefusedModeInputs, "first and last frame are one first_frame and one last_frame, not %d "+
			"and %d", count[RoleFirstFrame], count[RoleLastFrame])
	case mode == ModeReferences && len(inputs) == 0:
		return mode, refused(RefusedModeInputs, "the references mode takes at least one image, video or sound")
	}

	return mode, nil
}

// inferMode is the mode the inputs' roles say.
func inferMode(count map[string]int) string {
	switch {
	case count[RoleLastFrame] > 0:
		return ModeFirstLastFrame
	case count[RoleFirstFrame] > 0:
		return ModeFirstFrame
	case count[RoleReferenceImage]+count[RoleReferenceVideo]+count[RoleReferenceAudio] > 0:
		return ModeReferences
	}

	return ModeText
}

// Capabilities are what a model takes; for one the table does not know, an endpoint id above all, those of the
// model Ark last named on its tasks (BeyondPilot#1156, design decision 4), once it has named one.
func (s *Service) Capabilities(ctx context.Context, model string) Capabilities {
	c := CapabilitiesOf(model)
	if c.Known {
		return c
	}

	learned, err := store.New(s.db).LearnedArkModel(ctx, model)
	if err != nil {
		return c
	}

	if l := CapabilitiesOf(learned); l.Known {
		return l
	}

	return c
}

// Generate sends a request to the first provider in the owner's order that is on, with its keys least recently used
// first, and keeps it as a queued job. It returns once the provider took it; the poller follows it from there.
func (s *Service) Generate(ctx context.Context, req Request) (Job, error) {
	req, err := check(req)
	if err != nil {
		return Job{}, err
	}

	hash := requestHash(req)

	if req.ChatID != "" {
		release, err := s.hold(ctx, req.ChatID+"\x00"+hash)
		if err != nil {
			return Job{}, err
		}

		defer release()
	}

	if open, ok, err := s.openRequest(ctx, req.ChatID, hash); err != nil || ok {
		return open, err
	}

	set, err := s.settings(ctx)
	if err != nil {
		return Job{}, err
	}

	provider := ""

	for _, p := range set.Ordered() {
		if !slices.Contains(set.Off, p) && (req.Provider == "" || p == req.Provider) {
			provider = p

			break
		}
	}

	if provider == "" {
		return Job{}, fmt.Errorf("%w: every video provider asked is turned off", ErrUnavailable)
	}

	keys, err := s.keys(ctx)
	if err != nil {
		return Job{}, err
	}

	if len(keys[provider]) == 0 {
		return Job{}, fmt.Errorf("%w: %s has no key; keep one in the vault as %s", ErrUnavailable, provider,
			KeyName(provider, 1))
	}

	model := set.Model(provider)
	if err := s.Capabilities(ctx, model).refuse(model, req); err != nil {
		return Job{}, err
	}

	if req.Draft && req.Resolution == "" {
		req.Resolution = DraftResolution
	}

	id := platform.NewID("vgen")

	addresses, err := s.keepInputs(ctx, id, req.Inputs)
	if err != nil {
		return Job{}, err
	}

	params := Params{
		Mode: req.Mode, Duration: req.Duration, Resolution: req.Resolution, Ratio: req.Ratio, Audio: req.Audio,
		Seed: req.Seed, Draft: req.Draft, Task: req.Task, Kept: len(req.Inputs) > 0,
	}
	for _, in := range req.Inputs {
		params.Inputs = append(params.Inputs, InputParam{
			Role: in.Role, MIME: in.MIME, Bytes: len(in.Data), Seconds: in.Seconds,
		})
	}

	return s.ask(ctx, asked{
		id: id, provider: provider, model: model, prompt: req.Prompt, params: params, hash: hash, by: req.By,
		chatID: req.ChatID, keys: keys[provider], body: createBody(model, req, addresses),
	})
}

// asked is a request ready to be sent.
type asked struct {
	id, provider, model, prompt, hash, by, chatID string
	// reopen is a draft whose addresses answer again once Ark has taken this final, since Ark may fetch its media again.
	reopen string
	params Params
	keys   []Key
	body   arkCreate
}

// ask sends a request and keeps its job; on a refusal its kept inputs are dropped and its ledger row written.
func (s *Service) ask(ctx context.Context, a asked) (Job, error) {
	keyID, _ := s.keyOf(ctx, a.chatID)
	start := s.cfg.Clock.Now()

	raw, err := json.Marshal(a.params)
	if err != nil {
		s.dropInputs(ctx, a.id)

		return Job{}, fmt.Errorf("writing the parameters: %w", err)
	}

	task, key, err := s.submit(ctx, a.keys, a.body)
	if err != nil {
		s.dropInputs(ctx, a.id)
		// Nothing runs at the provider: the request ends here, with its ledger row.
		s.record(ctx, Usage{
			KeyID: keyID, Provider: a.provider, Model: a.model, Error: err.Error(), Duration: s.cfg.Clock.Now().Sub(start),
		})

		return Job{}, err
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if a.reopen != "" {
			err := q.ExtendGenerationMedia(ctx, store.ExtendGenerationMediaParams{
				GenerationID: a.reopen, Until: now + defaultExpiresAfter.Milliseconds(),
			})
			if err != nil {
				return err
			}
		}

		return q.InsertGeneration(ctx, store.InsertGenerationParams{
			ID: a.id, Provider: a.provider, Model: a.model, Prompt: a.prompt, Params: string(raw), TaskID: task,
			KeyName: key, RequestedBy: a.by, ChatID: a.chatID, GatewayKeyID: keyID, RequestHash: a.hash,
			DraftOf: a.params.DraftOf, ExpiresAt: now + defaultExpiresAfter.Milliseconds(), Now: now,
		})
	})
	if err != nil {
		// Ark has the task, but no job will end to close the final's files and addresses.
		s.dropInputs(ctx, a.id)

		return Job{}, fmt.Errorf("keeping the video request: %w", err)
	}

	s.cfg.Logger.InfoContext(ctx, "a video was asked for", slog.String("event", "videogen.submitted"),
		slog.String("id", a.id), slog.String("provider", a.provider), slog.String("model", a.model),
		slog.String("mode", a.params.Mode), slog.String("task", task), slog.String("key", key))

	return s.Get(ctx, a.id)
}

// requestHash names what a request asks for: everything the provider is sent, the inputs by their bytes' hash.
func requestHash(req Request) string {
	h := sha256.New()

	field := func(v string) { _, _ = fmt.Fprintf(h, "%d:%s;", len(v), v) }

	audio := ""
	if req.Audio != nil {
		audio = strconv.FormatBool(*req.Audio)
	}

	for _, v := range []string{req.Prompt, req.Provider, strconv.Itoa(req.Duration), req.Resolution, req.Ratio, audio} {
		field(v)
	}

	// A seed, a mode other than text and a draft are named only when asked, so the open requests kept before them
	// keep their names.
	if req.Seed != nil {
		field("seed=" + strconv.FormatInt(*req.Seed, 10))
	}

	if req.Mode != "" && req.Mode != ModeText {
		field("mode=" + req.Mode)
	}

	if req.Draft {
		field("draft")
	}

	if req.Task != "" {
		field("task=" + req.Task)
	}

	for _, in := range req.Inputs {
		sum := sha256.Sum256(in.Data)
		field(in.Role)
		field(in.MIME)
		field(hex.EncodeToString(sum[:]))
	}

	return hex.EncodeToString(h.Sum(nil))
}

// hold takes the lock of a chat's request and returns its release, stopping if ctx ends while waiting.
func (s *Service) hold(ctx context.Context, key string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s.mu.Lock()

	l := s.asking[key]
	if l == nil {
		l = &requestLock{sem: make(chan struct{}, 1)}
		s.asking[key] = l
	}

	l.holders++
	s.mu.Unlock()

	release := func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		if l.holders--; l.holders == 0 {
			delete(s.asking, key)
		}
	}

	select {
	case l.sem <- struct{}{}:
		return func() {
			<-l.sem
			release()
		}, nil
	case <-ctx.Done():
		release()

		return nil, ctx.Err()
	}
}

// openRequest is the open job of a chat that asks for the same request (issue #2474, row 4), as OpenClaw's duplicate
// guard answers a session's task of the same request key (src/agents/tools/video-generate-tool.ts:420): a model that
// calls the tool again while its video is made does not pay for a second one. A request of no chat has none.
func (s *Service) openRequest(ctx context.Context, chatID, hash string) (Job, bool, error) {
	if chatID == "" {
		return Job{}, false, nil
	}

	row, err := store.New(s.db).OpenGenerationOfRequest(ctx, store.OpenGenerationOfRequestParams{
		ChatID: chatID, RequestHash: hash,
	})

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Job{}, false, nil
	case err != nil:
		return Job{}, false, fmt.Errorf("reading the chat's open video requests: %w", err)
	}

	j := jobOf(row)
	j.Repeat = true

	return j, true, nil
}

// submit asks each key in turn until one takes the request: the next on a refusal of the key (401, 403, 429), as the
// speech service moves on (speech.go, eachFrom); another 4xx is the caller's request, and a 5xx or a network failure
// would meet every key.
func (s *Service) submit(ctx context.Context, keys []Key, body arkCreate) (task, key string, err error) {
	var reasons []string

	for _, k := range s.leastRecentlyUsed(keys) {
		s.use(k.Name)

		task, err := s.create(ctx, k.Value, body)
		if err == nil {
			return task, k.Name, nil
		}

		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}

		s.cfg.Logger.WarnContext(ctx, "a video key failed", slog.String("event", "videogen.key_failed"),
			slog.String("key", k.Name), slog.String("error", err.Error()))

		reasons = append(reasons, "key "+k.Name+": "+err.Error())

		var refused *arkError
		if errors.As(err, &refused) && refused.caller() {
			return "", "", fmt.Errorf("%w: %s", ErrInvalid, refused.Error())
		}

		if !errors.As(err, &refused) || !refused.keys() {
			// Not the key's: another key of the provider would meet it too.
			break
		}
	}

	return "", "", fmt.Errorf("%w: %s", ErrFailed, strings.Join(reasons, "; "))
}

// Get answers a job.
func (s *Service) Get(ctx context.Context, id string) (Job, error) {
	row, err := store.New(s.db).GetGeneration(ctx, id)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Job{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	case err != nil:
		return Job{}, fmt.Errorf("reading generated video %s: %w", id, err)
	}

	return jobOf(row), nil
}

// File is the path of a done video's file: video.mp4, or thumbnail.jpg when it has one.
func (s *Service) File(ctx context.Context, id, name string) (string, error) {
	j, err := s.Get(ctx, id)
	if err != nil {
		return "", err
	}

	switch {
	case j.State != Succeeded:
		return "", fmt.Errorf("%w: %s is %s", ErrNotReady, id, j.State)
	case name == thumbFile && !j.Thumbnail:
		return "", fmt.Errorf("%w: %s has no thumbnail", ErrNotFound, id)
	case name != videoFile && name != thumbFile:
		return "", fmt.Errorf("%w: %s", ErrNotFound, name)
	}

	return filepath.Join(s.cfg.Dir, j.ID, name), nil
}

func jobOf(r store.VideoGeneration) Job {
	j := Job{
		ID: r.ID, State: r.State, Provider: r.Provider, Model: r.Model, Prompt: r.Prompt, TaskID: r.TaskID,
		By: r.RequestedBy, ChatID: r.ChatID, Error: r.Error, PollFailures: int(r.PollFailures),
		ExpiresAt: time.UnixMilli(r.ExpiresAt), CompletionTokens: r.CompletionTokens, Duration: int(r.DurationS),
		Resolution: r.Resolution, Ratio: r.Ratio, FileBytes: r.FileBytes, Thumbnail: r.Thumbnail != 0,
		CreatedAt: time.UnixMilli(r.CreatedAt), UpdatedAt: time.UnixMilli(r.UpdatedAt), ArkModel: r.ArkModel,
		keyName: r.KeyName,
	}

	// A row's parameters are written by Generate alone; one that cannot be read shows none.
	_ = json.Unmarshal([]byte(r.Params), &j.Params)

	if len(j.Params.Inputs) == 0 {
		j.Params.Inputs = j.Params.Images
	}

	j.Params.Images = nil

	if j.Params.Mode == "" {
		count := map[string]int{}
		for _, in := range j.Params.Inputs {
			count[in.Role]++
		}

		j.Params.Mode = inferMode(count)
	}

	if r.Seed.Valid {
		seed := r.Seed.Int64
		j.Seed = &seed
	}

	if r.FinishedAt.Valid {
		j.FinishedAt = time.UnixMilli(r.FinishedAt.Int64)
	}

	return j
}

func (s *Service) keyOf(ctx context.Context, chatID string) (string, bool) {
	if s.cfg.Ledger == nil || chatID == "" {
		return "", false
	}

	return s.cfg.Ledger.KeyOf(ctx, chatID)
}

// record writes a ledger row, whether or not the caller stayed; a request of no chat's key has none, as an image of
// another token has none (modelgateway/metered_images.go).
func (s *Service) record(ctx context.Context, u Usage) {
	if s.cfg.Ledger == nil || u.KeyID == "" {
		return
	}

	ctx = context.WithoutCancel(ctx)
	if err := s.cfg.Ledger.Record(ctx, u); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "recording a video request", slog.String("event", "videogen.usage_failed"),
			slog.String("error", err.Error()))
	}
}

func (s *Service) write(ctx context.Context, fn func(q *store.Queries, now int64) error) error {
	tx, err := sqlite.BeginWrite(ctx, s.db)
	if err != nil {
		return fmt.Errorf("beginning a transaction: %w", err)
	}

	if err := fn(store.New(tx.Tx), s.cfg.Clock.Now().UnixMilli()); err != nil {
		return errors.Join(err, tx.Rollback())
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing: %w", err)
	}

	return nil
}

// dataURL is a frame as Ark takes it inline (bifrost's sanitizeSeedanceMediaURL takes data URIs).
func dataURL(in Input) string {
	return "data:" + in.MIME + ";base64," + base64.StdEncoding.EncodeToString(in.Data)
}
