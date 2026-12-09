package videogen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// A video a chat asked for goes back to that chat (issue #2474, rows 4 and 6): when its job ends the chat is woken
// with one line that says how it ended, as a background command's end wakes it, and a video that succeeded is named
// by a MEDIA reference that the Channels send as they send a file of the Bot's folder (channels/media.go), as Hermes
// sends video_generate's file with a MEDIA: tag (gateway/run_media_append.py:23).

// ErrTooLarge is a video larger than what is sent.
var ErrTooLarge = errors.New("the video is too large to send")

const mediaDir = "generated-videos"

// MediaRef is how a MEDIA line names a generated video: its file's place beside the database.
func MediaRef(id string) string { return mediaDir + "/" + id + "/" + videoFile }

// Media is a video's file as a chat is sent it.
type Media struct {
	Name string
	Data []byte
}

// Media reads the video a MEDIA reference names, made at the request of by, up to limit bytes. ok is false when ref
// names no generated video, so that it is a path of the Bot's folder. A video of another, or none, is ErrNotFound;
// one not done ErrNotReady; one over limit ErrTooLarge.
func (s *Service) Media(ctx context.Context, by, ref string, limit int64) (Media, bool, error) {
	id, ok := mediaID(ref)
	if !ok {
		return Media{}, false, nil
	}

	j, err := s.Get(ctx, id)

	switch {
	case err != nil:
		return Media{}, true, err
	case j.By != by:
		return Media{}, true, fmt.Errorf("%w: %s", ErrNotFound, id)
	}

	file, err := s.File(ctx, id, videoFile)
	if err != nil {
		return Media{}, true, err
	}

	f, err := os.Open(file) //nolint:gosec // a path of the service's own folder, by a job's id
	if err != nil {
		return Media{}, true, fmt.Errorf("opening generated video %s: %w", id, err)
	}

	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, limit+1))

	switch {
	case err != nil:
		return Media{}, true, fmt.Errorf("reading generated video %s: %w", id, err)
	case int64(len(data)) > limit:
		return Media{}, true, fmt.Errorf("%w: it is larger than %d MB", ErrTooLarge, limit>>20)
	}

	return Media{Name: id + ".mp4", Data: data}, true, nil
}

// mediaID is the job a MEDIA reference names, written as MediaRef gives it, with or without a leading ./.
func mediaID(ref string) (string, bool) {
	rest, ok := strings.CutPrefix(path.Clean(strings.TrimPrefix(ref, "./")), mediaDir+"/")
	if !ok {
		return "", false
	}

	id, ok := strings.CutSuffix(rest, "/"+videoFile)
	if !ok || !platform.IsID("vgen", id) {
		return "", false
	}

	return id, true
}

// DoneText is the line that wakes the chat that asked for a job that ended: what came of it and, for a video, the
// MEDIA line that sends it.
func DoneText(j Job) string {
	if j.State != Succeeded {
		return "The video " + j.ID + " asked for in this chat failed: " + strings.TrimRight(j.Error, ". ") +
			". Tell the owner why."
	}

	var made []string

	if j.Duration > 0 {
		made = append(made, strconv.Itoa(j.Duration)+" s")
	}

	for _, v := range []string{j.Resolution, j.Ratio} {
		if v != "" {
			made = append(made, v)
		}
	}

	what := ""
	if len(made) > 0 {
		what = " (" + strings.Join(made, ", ") + ")"
	}

	return "The video " + j.ID + " asked for in this chat is done" + what + ". To send it into the chat, put this " +
		"line on a line of its own in your reply, outside a code block: MEDIA:" + MediaRef(j.ID)
}
