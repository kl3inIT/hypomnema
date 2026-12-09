package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videos/ffmpeg"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

// Videos made from a prompt (issue #2474): the keys from the vault, what the owner set in the gateway, read at each
// request, and the ledger on the asking chat's gateway key. Files go in generated-videos/ beside the database.

// openVideoGen makes the videos' service; its poller is started with the other background loops.
func openVideoGen(
	cfg Config, pool *sqlite.DB, secrets *vault.Service, gateway *modelgateway.Service, chats modelgateway.ChatKeys,
	tools func(context.Context) (ffmpeg.Tools, error), logger *slog.Logger,
) (*videogen.Service, error) {
	svc, err := videogen.New(videogen.Config{
		DB: pool.WriteDB(), Dir: filepath.Join(filepath.Dir(cfg.Database.Path), "generated-videos"),
		Keys: videoKeys(secrets, logger), Settings: gateway.VideoSettings,
		Ledger: modelgateway.VideoLedger{Gateway: gateway, Chats: chats}, Tools: tools, Logger: logger,
	})
	if err != nil {
		return nil, fmt.Errorf("the generated videos: %w", err)
	}

	return svc, nil
}

// videoKeys reads the video providers' keys from the vault: every secret named as a key (videogen.KeyName), as
// speechKeys reads the audio providers' (audio.go).
func videoKeys(secrets *vault.Service, logger *slog.Logger) func(ctx context.Context) ([]videogen.Key, error) {
	return func(ctx context.Context) ([]videogen.Key, error) {
		all, err := secrets.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing the vault's secrets: %w", err)
		}

		var out []videogen.Key

		for _, sec := range all {
			provider, _, ok := videogen.ParseKeyName(sec.Name)
			if !ok {
				continue
			}

			opened, err := secrets.Open(ctx, sec.Name)

			switch {
			case errors.Is(err, vault.ErrNotFound), errors.Is(err, vault.ErrNotConfigured):
				continue
			case err != nil:
				logger.ErrorContext(ctx, "opening a video key", slog.String("event", "controlplane.video_key_failed"),
					slog.String("secret", sec.Name), slog.String("error", err.Error()))

				continue
			}

			out = append(out, videogen.Key{Provider: provider, Name: sec.Name, Value: opened.Payload[vault.KeyValue]})
		}

		return out, nil
	}
}
