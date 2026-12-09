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

// The roles a reference image plays (Ark's content[].role; Hermes' video_generation_tool).
const (
	RoleFirstFrame = "first_frame"
	RoleLastFrame  = "last_frame"
	RoleReference  = "reference_image"
)

// Roles are the roles a reference image may play.
func Roles() []string { return []string{RoleFirstFrame, RoleLastFrame, RoleReference} }

// Limits.
const (
	// MaxPrompt bounds a prompt.
	MaxPrompt = 4000
	// MinDuration and MaxDuration bound the seconds asked for (openclaw's byteplus provider, :28-29, 2 to 12; Ark
	// takes -1 for the model's choice, which is left out).
	MinDuration = 2
	MaxDuration = 12
	// MaxImages bounds the reference images (Ark takes up to 9 reference images).
	MaxImages = 9
	// MaxImageBytes bounds one reference image, as opencode's image tool bounds its input.
	MaxImageBytes = 10 << 20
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
	Resolutions = []string{"480p", "720p", "1080p"}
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

// Image is a reference image.
type Image struct {
	Role string
	MIME string
	Data []byte
}

// Request asks for a video.
type Request struct {
	Prompt string
	// Provider, when set, is the only provider asked.
	Provider string
	// Duration is the seconds asked for; 0: the model's default.
	Duration   int
	Resolution string
	Ratio      string
	// Audio asks for a sound track; nil: the model's default.
	Audio *bool
	// Seed makes the same request make the same video; nil: a random one.
	Seed   *int64
	Images []Image
	// By is who asks: "owner", or a Bot's id; ChatID the chat that asks, empty for none.
	By     string
	ChatID string
}

// Params are a request's parameters as the row keeps them: the images by their role and size, never their bytes.
type Params struct {
	Duration   int          `json:"duration,omitempty"`
	Resolution string       `json:"resolution,omitempty"`
	Ratio      string       `json:"ratio,omitempty"`
	Audio      *bool        `json:"audio,omitempty"`
	Seed       *int64       `json:"seed,omitempty"`
	Images     []ImageParam `json:"images,omitempty"`
}

// ImageParam is a reference image as the row keeps it.
type ImageParam struct {
	Role  string `json:"role"`
	MIME  string `json:"mime"`
	Bytes int    `json:"bytes"`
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
	// Repeat says Generate answered with an open job of the same chat that asks for the same, rather than a new one.
	Repeat bool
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

// check checks a request without asking anyone.
func check(req Request) (Request, error) {
	req.Prompt = strings.TrimSpace(req.Prompt)
	req.Provider = strings.ToLower(strings.TrimSpace(req.Provider))
	req.Resolution = strings.ToLower(strings.TrimSpace(req.Resolution))
	req.Ratio = strings.TrimSpace(req.Ratio)

	switch {
	case req.Prompt == "":
		return req, fmt.Errorf("%w: the prompt is empty", ErrInvalid)
	case utf8.RuneCountInString(req.Prompt) > MaxPrompt:
		return req, fmt.Errorf("%w: a prompt is at most %d characters", ErrInvalid, MaxPrompt)
	case req.Provider != "" && !slices.Contains(Providers(), req.Provider):
		return req, fmt.Errorf("%w: the provider is one of %s", ErrInvalid, strings.Join(Providers(), ", "))
	case req.Duration != 0 && (req.Duration < MinDuration || req.Duration > MaxDuration):
		return req, fmt.Errorf("%w: the duration is %d to %d seconds", ErrInvalid, MinDuration, MaxDuration)
	case req.Resolution != "" && !slices.Contains(Resolutions, req.Resolution):
		return req, fmt.Errorf("%w: the resolution is %s", ErrInvalid, strings.Join(Resolutions, ", "))
	case req.Ratio != "" && !slices.Contains(Ratios, req.Ratio):
		return req, fmt.Errorf("%w: the ratio is %s", ErrInvalid, strings.Join(Ratios, ", "))
	case req.Seed != nil && (*req.Seed < 0 || *req.Seed > MaxSeed):
		return req, fmt.Errorf("%w: a seed is 0 to %d; leave it out for a random one", ErrInvalid, MaxSeed)
	case len(req.Images) > MaxImages:
		return req, fmt.Errorf("%w: at most %d reference images", ErrInvalid, MaxImages)
	case req.By == "":
		return req, fmt.Errorf("%w: a request needs who asks", ErrInvalid)
	}

	for i, img := range req.Images {
		switch {
		case !slices.Contains(Roles(), img.Role):
			return req, fmt.Errorf("%w: image %d: the role is %s", ErrInvalid, i+1, strings.Join(Roles(), ", "))
		case len(img.Data) == 0 || len(img.Data) > MaxImageBytes:
			return req, fmt.Errorf("%w: image %d: an image is 1 byte to %d MB", ErrInvalid, i+1, MaxImageBytes>>20)
		case !strings.HasPrefix(img.MIME, "image/"):
			return req, fmt.Errorf("%w: image %d is %q, not an image", ErrInvalid, i+1, img.MIME)
		}
	}

	return req, nil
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
	if err := CapabilitiesOf(model).refuse(model, req); err != nil {
		return Job{}, err
	}

	keyID, _ := s.keyOf(ctx, req.ChatID)
	start := s.cfg.Clock.Now()

	task, key, err := s.submit(ctx, keys[provider], model, req)
	if err != nil {
		// Nothing runs at the provider: the request ends here, with its ledger row.
		s.record(ctx, Usage{
			KeyID: keyID, Provider: provider, Model: model, Error: err.Error(), Duration: s.cfg.Clock.Now().Sub(start),
		})

		return Job{}, err
	}

	params := Params{
		Duration: req.Duration, Resolution: req.Resolution, Ratio: req.Ratio, Audio: req.Audio, Seed: req.Seed,
	}
	for _, img := range req.Images {
		params.Images = append(params.Images, ImageParam{Role: img.Role, MIME: img.MIME, Bytes: len(img.Data)})
	}

	raw, err := json.Marshal(params)
	if err != nil {
		return Job{}, fmt.Errorf("writing the parameters: %w", err)
	}

	id := platform.NewID("vgen")

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		return q.InsertGeneration(ctx, store.InsertGenerationParams{
			ID: id, Provider: provider, Model: model, Prompt: req.Prompt, Params: string(raw), TaskID: task,
			KeyName: key, RequestedBy: req.By, ChatID: req.ChatID, GatewayKeyID: keyID, RequestHash: hash,
			ExpiresAt: now + defaultExpiresAfter.Milliseconds(), Now: now,
		})
	})
	if err != nil {
		return Job{}, fmt.Errorf("keeping the video request: %w", err)
	}

	s.cfg.Logger.InfoContext(ctx, "a video was asked for", slog.String("event", "videogen.submitted"),
		slog.String("id", id), slog.String("provider", provider), slog.String("model", model),
		slog.String("task", task), slog.String("key", key))

	return s.Get(ctx, id)
}

// requestHash names what a request asks for: everything the provider is sent, the images by their bytes' hash.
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

	// A seed is named only when asked, so the open requests kept before seeds keep their names.
	if req.Seed != nil {
		field("seed=" + strconv.FormatInt(*req.Seed, 10))
	}

	for _, img := range req.Images {
		sum := sha256.Sum256(img.Data)
		field(img.Role)
		field(img.MIME)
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
func (s *Service) submit(ctx context.Context, keys []Key, model string, req Request) (task, key string, err error) {
	var reasons []string

	for _, k := range s.leastRecentlyUsed(keys) {
		s.use(k.Name)

		task, err := s.create(ctx, k.Value, model, req)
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
		CreatedAt: time.UnixMilli(r.CreatedAt), UpdatedAt: time.UnixMilli(r.UpdatedAt),
	}

	// A row's parameters are written by Generate alone; one that cannot be read shows none.
	_ = json.Unmarshal([]byte(r.Params), &j.Params)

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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning a transaction: %w", err)
	}

	if err := fn(store.New(tx), s.cfg.Clock.Now().UnixMilli()); err != nil {
		return errors.Join(err, tx.Rollback())
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing: %w", err)
	}

	return nil
}

// dataURL is an image as Ark takes it inline (bifrost's sanitizeSeedanceMediaURL takes data URIs).
func dataURL(img Image) string {
	return "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
}
