package listeningmodule

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modules/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modules/listening/ytdlp"
)

// pinnedYtDlp is the yt-dlp YouTube's and TikTok's listening reads run (issue #1374): the control plane's own
// pinned yt-dlp and Deno in yt-dlp/ beside the database, installed in the background as ffmpeg is; with
// HYPOMNEMA_YTDLP=0 (off), a yt-dlp that says it is off, wrapping exec.ErrNotFound as a missing program does.
func pinnedYtDlp(ctx context.Context, off bool, dataDir string, logger *slog.Logger) listening.Command {
	if off {
		return func(context.Context, ...string) ([]byte, string, error) {
			return nil, "", fmt.Errorf("yt-dlp is off on this control plane (HYPOMNEMA_YTDLP=0): %w", exec.ErrNotFound)
		}
	}

	installer := ytdlp.New(ytdlp.Config{Dir: filepath.Join(dataDir, "yt-dlp"), Logger: logger})
	installer.Start(ctx)

	return installer.Run
}
