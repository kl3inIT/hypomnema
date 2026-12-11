package videogen

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// A job keeps its inputs (issue #2570, row 7) as files beside its video, generated-videos/<id>/inputs/<position>, so
// "Make again" restores the mode and every file, as BeyondPilot#1156 keeps seedance_job_input (design decision 6).
// Reference media go to Ark as addresses it fetches from the control plane's public address (design decision 3):
// MediaPath + a token of 32 random bytes, kept only as its SHA-256, that answers until the job ends or Ark's deadline
// for it passes, without a sign-in and read-only. Never a presigned S3 URL, which ends with the credentials that
// signed it.

// MediaPath is where Ark fetches a reference: MediaPath + its token.
const MediaPath = "/api/v1/video/media/"

const inputsDir = "inputs"

// keepInputs writes a job's inputs and the addresses of its references, by their position; none is written when a
// reference cannot be given an address Ark reaches.
func (s *Service) keepInputs(ctx context.Context, id string, inputs []Input) (map[int]string, error) {
	if len(inputs) == 0 {
		return map[int]string{}, nil
	}

	if slices.ContainsFunc(inputs, func(in Input) bool { return reference(in.Role) }) &&
		!strings.HasPrefix(s.cfg.PublicURL, "https://") {
		return nil, refused(RefusedNoPublicOrigin, "")
	}

	dir := filepath.Join(s.cfg.Dir, id, inputsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("making the inputs' folder: %w", err)
	}

	addresses := map[int]string{}
	hashes := map[int]string{}

	for i, in := range inputs {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), in.Data, 0o600); err != nil {
			s.dropInputs(ctx, id)

			return nil, fmt.Errorf("keeping input %d: %w", i+1, err)
		}

		if !reference(in.Role) {
			continue
		}

		// Two of rand.Text's 128 random bits: 256 bits, as BeyondPilot#1156's 32 bytes.
		token := rand.Text() + rand.Text()
		sum := sha256.Sum256([]byte(token))
		hashes[i] = hex.EncodeToString(sum[:])
		addresses[i] = strings.TrimRight(s.cfg.PublicURL, "/") + MediaPath + token
	}

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		for i, hash := range hashes {
			if err := q.InsertGenerationMedia(ctx, store.InsertGenerationMediaParams{
				TokenHash: hash, GenerationID: id, Position: int64(i),
				ExpiresAt: now + defaultExpiresAfter.Milliseconds(), Now: now,
			}); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		s.dropInputs(ctx, id)

		return nil, fmt.Errorf("keeping the references' addresses: %w", err)
	}

	return addresses, nil
}

// dropInputs removes what keepInputs wrote for a request Ark did not take.
func (s *Service) dropInputs(ctx context.Context, id string) {
	ctx = context.WithoutCancel(ctx)

	if err := s.write(ctx, func(q *store.Queries, _ int64) error {
		return q.DeleteGenerationMedia(ctx, id)
	}); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "dropping a refused request's addresses",
			slog.String("event", "videogen.write_failed"), slog.String("id", id), slog.String("error", err.Error()))
	}

	_ = os.RemoveAll(filepath.Join(s.cfg.Dir, id))
}

// expireMedia closes the addresses of a job that ended, and of the draft a final was made from.
func (s *Service) expireMedia(ctx context.Context, ids ...string) {
	err := s.write(ctx, func(q *store.Queries, now int64) error {
		for _, id := range ids {
			if id == "" {
				continue
			}

			if err := q.ExpireGenerationMedia(ctx, store.ExpireGenerationMediaParams{
				GenerationID: id, Now: now,
			}); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "closing a video's reference addresses",
			slog.String("event", "videogen.write_failed"), slog.String("error", err.Error()))
	}
}

// InputFile is the path and media type of a job's input, by its position.
func (s *Service) InputFile(ctx context.Context, id string, position int) (string, string, error) {
	j, err := s.Get(ctx, id)
	if err != nil {
		return "", "", err
	}

	switch {
	case position < 0 || position >= len(j.Params.Inputs):
		return "", "", fmt.Errorf("%w: %s has no input %d", ErrNotFound, id, position)
	case !j.Params.Kept:
		return "", "", fmt.Errorf("%w: the inputs of %s were not kept", ErrNotFound, id)
	}

	return filepath.Join(s.cfg.Dir, id, inputsDir, strconv.Itoa(position)), j.Params.Inputs[position].MIME, nil
}

// ServeMedia answers Ark's fetch of a reference by its token while its address answers: no sign-in, read-only, never
// stored by a cache, and with ranges, since Ark may read a video in parts.
func (s *Service) ServeMedia(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if len(token) < 32 || len(token) > 128 {
		http.NotFound(w, r)

		return
	}

	sum := sha256.Sum256([]byte(token))

	row, err := store.New(s.db).GenerationMediaOfToken(r.Context(), store.GenerationMediaOfTokenParams{
		TokenHash: hex.EncodeToString(sum[:]), Now: s.cfg.Clock.Now().UnixMilli(),
	})

	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)

		return
	case err != nil:
		http.Error(w, "the reference could not be read", http.StatusInternalServerError)

		return
	}

	j, err := s.Get(r.Context(), row.GenerationID)
	// A row is written before its job, which is kept once Ark took the task: until then its params are those kept
	// on disk alone, so the type is read from the bytes.
	mime := ""
	if err == nil && int(row.Position) < len(j.Params.Inputs) {
		mime = j.Params.Inputs[row.Position].MIME
	}

	f, err := os.Open(filepath.Join(s.cfg.Dir, row.GenerationID, inputsDir, strconv.FormatInt(row.Position, 10)))
	if err != nil {
		http.NotFound(w, r)

		return
	}

	defer func() { _ = f.Close() }()

	if mime == "" {
		head := make([]byte, 512)
		n, _ := io.ReadFull(f, head)
		mime = http.DetectContentType(head[:n])
	}

	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "", time.Time{}, f)
}

// FinalRequest makes a final from a draft.
type FinalRequest struct {
	// DraftID is the draft's job.
	DraftID    string
	Resolution string
	By         string
	ChatID     string
}

// Final makes a final from a draft that succeeded in the last 14 days (issue #2570, row 4): a new job, asked with the
// key that made the draft, that keeps the draft's mode, inputs, ratio, length, seed and sound as Ark reuses them.
func (s *Service) Final(ctx context.Context, req FinalRequest) (Job, error) {
	res := strings.ToLower(strings.TrimSpace(req.Resolution))
	if req.By == "" {
		return Job{}, fmt.Errorf("%w: a request needs who asks", ErrInvalid)
	}

	draft, err := s.Get(ctx, req.DraftID)

	switch {
	case err != nil:
		return Job{}, err
	case !draft.Params.Draft:
		return Job{}, refused(RefusedFinal, "%s is not a draft", draft.ID)
	case draft.State != Succeeded:
		return Job{}, refused(RefusedFinal, "the draft %s is %s", draft.ID, draft.State)
	case s.cfg.Clock.Now().Sub(draft.CreatedAt) > draftLife:
		return Job{}, refused(RefusedFinal, "the draft was asked on %s", draft.CreatedAt.UTC().Format(time.DateOnly))
	case !slices.Contains(FinalResolutions(), res):
		return Job{}, refused(RefusedFinal, "a final is %s, not %q", strings.Join(FinalResolutions(), " or "), res)
	}

	c := s.Capabilities(ctx, draft.Model)
	if !slices.Contains(c.Resolutions, res) {
		return Job{}, refused(RefusedResolution, "%s makes %s, not %s", c.Name, strings.Join(c.Resolutions, ", "), res)
	}

	hash := requestHash(Request{Prompt: "final of " + draft.ID, Resolution: res})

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

	keys, err := s.keys(ctx)
	if err != nil {
		return Job{}, err
	}

	i := slices.IndexFunc(keys[draft.Provider], func(k Key) bool { return k.Name == draft.keyName })
	if i < 0 {
		return Job{}, fmt.Errorf("%w: the key %s that made the draft is no longer in the vault", ErrUnavailable,
			draft.keyName)
	}

	id, err := s.copyInputs(ctx, draft)
	if err != nil {
		return Job{}, err
	}

	params := draft.Params
	params.Draft, params.DraftOf, params.Resolution = false, draft.ID, res

	return s.ask(ctx, asked{
		id: id, provider: draft.Provider, model: draft.Model, prompt: draft.Prompt, params: params, hash: hash,
		by: req.By, chatID: req.ChatID, keys: keys[draft.Provider][i : i+1],
		body: finalBody(draft.Model, draft.TaskID, res),
	})
}

// copyFiles copies the draft's input files to the final's folder, both within the service's folder.
func (s *Service) copyFiles(draft Job, id string) error {
	root, err := os.OpenRoot(s.cfg.Dir)
	if err != nil {
		return fmt.Errorf("opening the videos' folder: %w", err)
	}
	defer func() { _ = root.Close() }()

	dir := filepath.Join(id, inputsDir)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("making the inputs' folder: %w", err)
	}

	for i := range draft.Params.Inputs {
		data, err := root.ReadFile(filepath.Join(draft.ID, inputsDir, strconv.Itoa(i)))
		if err == nil {
			err = root.WriteFile(filepath.Join(dir, strconv.Itoa(i)), data, 0o600)
		}

		if err != nil {
			return fmt.Errorf("copying the draft's input %d: %w", i+1, err)
		}
	}

	return nil
}

// copyInputs gives a final the draft's input files, for Make again, and opens the draft's addresses again while the
// final is made, since Ark may fetch its media again (BeyondPilot#1156, design decision 5, inferred there too).
func (s *Service) copyInputs(ctx context.Context, draft Job) (string, error) {
	id := platform.NewID("vgen")

	if draft.Params.Kept {
		if err := s.copyFiles(draft, id); err != nil {
			s.dropInputs(ctx, id)

			return "", err
		}
	}

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		return q.ExtendGenerationMedia(ctx, store.ExtendGenerationMediaParams{
			GenerationID: draft.ID, Until: now + defaultExpiresAfter.Milliseconds(),
		})
	})
	if err != nil {
		s.dropInputs(ctx, id)

		return "", fmt.Errorf("opening the draft's addresses: %w", err)
	}

	return id, nil
}

// Cancel cancels a job whose task is queued at Ark, a draft above all (issue #2570, row 4), as Ark's DELETE does only
// while it is queued; a task Ark runs already is ErrRunning.
func (s *Service) Cancel(ctx context.Context, id, by string) (Job, error) {
	j, err := s.Get(ctx, id)
	if err != nil {
		return Job{}, err
	}

	if j.State != Queued {
		return Job{}, fmt.Errorf("%w: %s is %s", ErrRunning, id, j.State)
	}

	keys, err := s.keys(ctx)
	if err != nil {
		return Job{}, err
	}

	i := slices.IndexFunc(keys[j.Provider], func(k Key) bool { return k.Name == j.keyName })
	if i < 0 {
		return Job{}, fmt.Errorf("%w: the key %s that made the task is no longer in the vault", ErrUnavailable,
			j.keyName)
	}

	if err := s.deleteTask(ctx, keys[j.Provider][i].Value, j.TaskID); err != nil {
		var refusedErr *arkError
		if errors.As(err, &refusedErr) && refusedErr.Status == http.StatusConflict {
			return Job{}, fmt.Errorf("%w: %s", ErrRunning, refusedErr.Error())
		}

		return Job{}, fmt.Errorf("%w: %w", ErrFailed, err)
	}

	row, err := store.New(s.db).GetGeneration(ctx, id)
	if err != nil {
		return Job{}, fmt.Errorf("reading generated video %s: %w", id, err)
	}

	s.fail(ctx, row, "canceled by "+by+" while it was queued", 0, row.Model)

	return s.Get(ctx, id)
}
