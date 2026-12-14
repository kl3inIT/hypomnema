package videogen

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen/internal/store"
)

// The poller (issue #2474, row 3): every PollEvery it asks the provider for each open task, as new-api's task
// polling does (service/task_polling.go). A poll that fails counts; after MaxPollFailures in a row the job fails
// (new-api's recordPollFailure, :863-883), and so does one whose deadline, Ark's execution_expires_after from the
// task's creation, has passed. A task that succeeded is downloaded before the job is marked done, since its link
// expires after 24 hours (openclaw's saveMediaBuffer, Hermes' save_url_video); a download that fails is a poll that
// failed, tried again at the next.

// The poller also sweeps the reference addresses (issue #2595), at its start and then once a day, as the gateway's
// purge deletes what it no longer needs on a schedule (modelgateway/purge.go; Coder's dbpurge). An address that
// closed may answer again while a final is made from its draft (ExtendGenerationMedia), which Final allows for
// draftLife from the draft's creation: one that closed longer ago than that, and a day to spare, is deleted. A job's
// files are kept, as its video is: no rule deletes them.
const (
	sweepEvery = 24 * time.Hour
	mediaKept  = draftLife + 24*time.Hour
)

// Run polls the open jobs, and sweeps the old reference addresses, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.PollEvery)
	defer ticker.Stop()

	var swept time.Time

	for {
		if now := s.cfg.Clock.Now(); now.Sub(swept) >= sweepEvery {
			s.Sweep(ctx)
			swept = now
		}

		s.Poll(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sweep deletes the reference addresses that closed longer ago than any final may open them again.
func (s *Service) Sweep(ctx context.Context) {
	var n int64

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		var err error

		n, err = q.DeleteGenerationMediaExpiredBefore(ctx, now-mediaKept.Milliseconds())

		return err
	})
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "sweeping the old reference addresses", slog.String("event", "videogen.write_failed"),
			slog.String("error", err.Error()))

		return
	}

	if n > 0 {
		s.cfg.Logger.InfoContext(ctx, "old reference addresses deleted", slog.String("event", "videogen.media_swept"),
			slog.Int64("rows", n))
	}
}

// Poll asks once for each open job.
func (s *Service) Poll(ctx context.Context) {
	rows, err := store.New(s.db).ListOpenGenerations(ctx)
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "reading the open video requests", slog.String("event", "videogen.list_failed"),
			slog.String("error", err.Error()))

		return
	}

	if len(rows) == 0 {
		return
	}

	keys, err := s.keys(ctx)
	if err != nil {
		return
	}

	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}

		s.poll(ctx, row, keys)
	}
}

func (s *Service) poll(ctx context.Context, row store.VideoGeneration, keys map[string][]Key) {
	if !s.cfg.Clock.Now().Before(time.UnixMilli(row.ExpiresAt)) {
		s.fail(ctx, row, "the provider's deadline passed before the video was done", 0, row.Model)

		return
	}

	key := ""

	for _, k := range keys[row.Provider] {
		if k.Name == row.KeyName {
			key = k.Value
		}
	}

	if key == "" {
		s.pollFailed(ctx, row, fmt.Errorf("the key %s that made the task is no longer in the vault", row.KeyName))

		return
	}

	task, err := s.task(ctx, key, row.TaskID)
	if err != nil {
		s.pollFailed(ctx, row, err)

		return
	}

	model := row.Model
	if task.Model != "" {
		model = task.Model
		s.learn(ctx, row, task.Model)
	}

	var tokens int64
	if task.Usage != nil {
		tokens = task.Usage.CompletionTokens
	}

	state, err := stateOf(task.Status)

	switch {
	case err != nil:
		s.fail(ctx, row, err.Error(), tokens, model)
	case state == Failed:
		s.fail(ctx, row, task.failure(), tokens, model)
	case state == Succeeded:
		s.succeed(ctx, row, task, model, tokens)
	default:
		expires := row.ExpiresAt
		if at, ok := task.expiresAt(); ok {
			expires = at.UnixMilli()
		}

		if err := s.write(ctx, func(q *store.Queries, now int64) error {
			return q.SetGenerationPolled(ctx, store.SetGenerationPolledParams{
				ID: row.ID, State: state, ExpiresAt: expires, Now: now,
			})
		}); err != nil {
			s.cfg.Logger.ErrorContext(ctx, "keeping a video request's state", slog.String("event", "videogen.write_failed"),
				slog.String("id", row.ID), slog.String("error", err.Error()))
		}
	}
}

// learn keeps the model Ark named on a task, which tells what an endpoint serves (issue #2570).
func (s *Service) learn(ctx context.Context, row store.VideoGeneration, arkModel string) {
	if row.ArkModel == arkModel {
		return
	}

	if err := s.write(ctx, func(q *store.Queries, _ int64) error {
		return q.SetGenerationArkModel(ctx, store.SetGenerationArkModelParams{ID: row.ID, ArkModel: arkModel})
	}); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "keeping the model Ark named", slog.String("event", "videogen.write_failed"),
			slog.String("id", row.ID), slog.String("error", err.Error()))
	}
}

// pollFailed counts a poll that failed, and fails the job at the last one allowed.
func (s *Service) pollFailed(ctx context.Context, row store.VideoGeneration, cause error) {
	s.cfg.Logger.WarnContext(ctx, "a video poll failed", slog.String("event", "videogen.poll_failed"),
		slog.String("id", row.ID), slog.String("task", row.TaskID), slog.String("error", cause.Error()))

	var failures int64

	if err := s.write(ctx, func(q *store.Queries, now int64) error {
		var err error

		failures, err = q.AddGenerationPollFailure(ctx, store.AddGenerationPollFailureParams{
			ID: row.ID, Error: cause.Error(), Now: now,
		})

		return err
	}); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			s.cfg.Logger.ErrorContext(ctx, "counting a failed video poll", slog.String("event", "videogen.write_failed"),
				slog.String("id", row.ID), slog.String("error", err.Error()))
		}

		return
	}

	if failures >= int64(s.cfg.MaxPollFailures) {
		s.fail(ctx, row, strconv.FormatInt(failures, 10)+" polls failed in a row; the last: "+cause.Error(), 0,
			row.Model)
	}
}

// fail ends a job that failed, with its ledger row.
func (s *Service) fail(ctx context.Context, row store.VideoGeneration, why string, tokens int64, model string) {
	var ended bool

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.FailGeneration(ctx, store.FailGenerationParams{
			ID: row.ID, Error: why, CompletionTokens: tokens, Now: now,
		})
		ended = n == 1

		return err
	})
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "failing a video request", slog.String("event", "videogen.write_failed"),
			slog.String("id", row.ID), slog.String("error", err.Error()))

		return
	}

	if !ended {
		return
	}

	s.expireMedia(ctx, row.ID, row.DraftOf)
	s.cfg.Logger.WarnContext(ctx, "a video request failed", slog.String("event", "videogen.failed"),
		slog.String("id", row.ID), slog.String("task", row.TaskID), slog.String("why", why))
	s.record(ctx, Usage{
		KeyID: row.GatewayKeyID, Provider: row.Provider, Model: model, CompletionTokens: tokens, Error: why,
		Duration: s.cfg.Clock.Now().Sub(time.UnixMilli(row.CreatedAt)),
	})
	s.done(ctx, row.ID)
}

// succeed downloads a task's video and its thumbnail, then ends the job.
func (s *Service) succeed(ctx context.Context, row store.VideoGeneration, task arkTask, model string, tokens int64) {
	if task.Content == nil || task.Content.VideoURL == "" {
		s.fail(ctx, row, "the provider answered a video without its link", tokens, model)

		return
	}

	dir := filepath.Join(s.cfg.Dir, row.ID)

	size, err := s.download(ctx, task.Content.VideoURL, dir)
	if err != nil {
		s.pollFailed(ctx, row, fmt.Errorf("downloading the video: %w", err))

		return
	}

	thumbnail := s.thumbnail(ctx, row.ID, dir)

	params := store.SucceedGenerationParams{
		ID: row.ID, CompletionTokens: tokens, Resolution: task.Resolution, Ratio: task.Ratio, FileBytes: size,
		Thumbnail: flag(thumbnail),
	}

	if task.Seed != nil {
		params.Seed = sql.NullInt64{Int64: *task.Seed, Valid: true}
	}

	if d, err := task.Duration.Int64(); err == nil {
		params.DurationS = d
	}

	var ended bool

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		params.Now = now
		n, err := q.SucceedGeneration(ctx, params)
		ended = n == 1

		return err
	})
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "ending a video request", slog.String("event", "videogen.write_failed"),
			slog.String("id", row.ID), slog.String("error", err.Error()))

		return
	}

	if !ended {
		return
	}

	s.expireMedia(ctx, row.ID, row.DraftOf)
	s.cfg.Logger.InfoContext(ctx, "a video was made", slog.String("event", "videogen.succeeded"),
		slog.String("id", row.ID), slog.String("task", row.TaskID), slog.Int64("bytes", size),
		slog.Int64("tokens", tokens))
	s.record(ctx, Usage{
		KeyID: row.GatewayKeyID, Provider: row.Provider, Model: model, CompletionTokens: tokens,
		Duration: s.cfg.Clock.Now().Sub(time.UnixMilli(row.CreatedAt)),
	})
	s.done(ctx, row.ID)
}

// done tells OnDone of a job that has just ended, as it is now.
func (s *Service) done(ctx context.Context, id string) {
	if s.cfg.OnDone == nil {
		return
	}

	ctx = context.WithoutCancel(ctx)

	j, err := s.Get(ctx, id)
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "reading a video request that ended", slog.String("event", "videogen.read_failed"),
			slog.String("id", id), slog.String("error", err.Error()))

		return
	}

	s.cfg.OnDone(ctx, j)
}

// download writes the video to dir/video.mp4, whole or not at all.
func (s *Service) download(ctx context.Context, link, dir string) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return 0, fmt.Errorf("the link: %w", err)
	}

	resp, err := s.cfg.Client.Do(req)
	if err != nil {
		return 0, err
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("making its folder: %w", err)
	}

	part, err := os.CreateTemp(dir, ".video-*.part")
	if err != nil {
		return 0, fmt.Errorf("making its file: %w", err)
	}

	defer func() { _ = os.Remove(part.Name()) }()

	size, err := io.Copy(part, io.LimitReader(resp.Body, maxVideoBytes+1))

	switch closeErr := part.Close(); {
	case err != nil:
		return 0, fmt.Errorf("receiving it: %w", err)
	case closeErr != nil:
		return 0, fmt.Errorf("writing it: %w", closeErr)
	case size > maxVideoBytes:
		return 0, fmt.Errorf("it is over %d MB", maxVideoBytes>>20)
	case size == 0:
		return 0, errors.New("it is empty")
	}

	if err := os.Rename(part.Name(), filepath.Join(dir, videoFile)); err != nil {
		return 0, fmt.Errorf("putting it in place: %w", err)
	}

	return size, nil
}

// thumbnail makes the video's first frame its thumbnail; a video without one is still done.
func (s *Service) thumbnail(ctx context.Context, id, dir string) bool {
	if s.cfg.Tools == nil {
		return false
	}

	tools, err := s.cfg.Tools(ctx)
	if err == nil {
		err = s.cfg.Thumbnail(ctx, tools, filepath.Join(dir, videoFile), filepath.Join(dir, thumbFile))
	}

	if err != nil {
		s.cfg.Logger.WarnContext(ctx, "a generated video has no thumbnail", slog.String("event", "videogen.thumbnail_failed"),
			slog.String("id", id), slog.String("error", err.Error()))

		return false
	}

	return true
}

func flag(b bool) int64 {
	if b {
		return 1
	}

	return 0
}
