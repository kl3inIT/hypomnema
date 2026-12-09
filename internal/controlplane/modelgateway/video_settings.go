package modelgateway

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

// What the owner sets for the video providers (issue #2474, row 1), kept as the audio providers' settings are
// (audio_settings.go): a switch for each, all on until turned off, the order they are asked in, and the model each
// is asked with, a model's name or an Ark endpoint id (ep-…). Read at each request, so a change counts from the
// next. Each request ends in one usage row, video/<model>, with the tokens the provider reports, unpriced, as an
// image is (images_http.go, RecordImageCall).

// ModelVideoPrefix starts the model a video request is recorded under: video/<model>.
const ModelVideoPrefix = "video/"

// VideoSettings reads what the owner set, for each request.
func (s *Service) VideoSettings(ctx context.Context) (videogen.Settings, error) {
	rows, err := s.read().ListGatewayVideoProviders(ctx)
	if err != nil {
		return videogen.Settings{}, fmt.Errorf("reading the video providers' settings: %w", err)
	}

	var (
		out    videogen.Settings
		placed []store.GatewayVideoProvider
	)

	for _, r := range rows {
		if r.Off != 0 {
			out.Off = append(out.Off, r.Provider)
		}

		if r.Model != "" {
			if out.Models == nil {
				out.Models = map[string]string{}
			}

			out.Models[r.Provider] = r.Model
		}

		if r.Position.Valid {
			placed = append(placed, r)
		}
	}

	slices.SortFunc(placed, func(a, b store.GatewayVideoProvider) int {
		return cmp.Or(cmp.Compare(a.Position.Int64, b.Position.Int64), cmp.Compare(a.Provider, b.Provider))
	})

	for _, r := range placed {
		out.Order = append(out.Order, r.Provider)
	}

	return out, nil
}

func checkVideoProvider(provider string) error {
	if !slices.Contains(videogen.Providers(), provider) {
		return fmt.Errorf("%w: no video provider %q", ErrNotFound, provider)
	}

	return nil
}

// SetVideoProvider switches a video provider on or off.
func (s *Service) SetVideoProvider(ctx context.Context, provider string, on bool) error {
	if err := checkVideoProvider(provider); err != nil {
		return err
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.SetGatewayVideoOff(ctx, store.SetGatewayVideoOffParams{
			Provider: provider, Off: flag(!on), Now: now,
		}); err != nil {
			return fmt.Errorf("switching video provider %s: %w", provider, err)
		}

		return nil
	})
}

// SetVideoModel keeps the model a provider is asked with: a model's name or an Ark endpoint id; empty: its default.
func (s *Service) SetVideoModel(ctx context.Context, provider, model string) error {
	model = strings.TrimSpace(model)

	if err := checkVideoProvider(provider); err != nil {
		return err
	}

	if err := videogen.CheckModel(model); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.SetGatewayVideoModel(ctx, store.SetGatewayVideoModelParams{
			Provider: provider, Model: model, Now: now,
		}); err != nil {
			return fmt.Errorf("setting video provider %s's model: %w", provider, err)
		}

		return nil
	})
}

// SetVideoOrder keeps the order the video providers are asked in: each once.
func (s *Service) SetVideoOrder(ctx context.Context, providers []string) error {
	all := videogen.Providers()
	if len(providers) != len(all) || !sameSet(providers, all) {
		return fmt.Errorf("%w: the order names each video provider once: %v", ErrInvalid, all)
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		for i, p := range providers {
			if err := q.SetGatewayVideoPosition(ctx, store.SetGatewayVideoPositionParams{
				Provider: p, Position: sql.NullInt64{Int64: int64(i + 1), Valid: true}, Now: now,
			}); err != nil {
				return fmt.Errorf("placing video provider %s: %w", p, err)
			}
		}

		return nil
	})
}

// RecordVideoCall records a video request on its key as video/<model>: the tokens the provider billed, none
// invented, and why it failed when it did.
func (s *Service) RecordVideoCall(ctx context.Context, u videogen.Usage) error {
	model := cmp.Or(u.Model, "auto")
	row := Usage{
		KeyID: u.KeyID, Model: ModelVideoPrefix + model, Provider: u.Provider, UpstreamModel: model, Attempts: 1,
		Outcome: OutcomeOK, Status: http.StatusOK, Tokens: Tokens{Completion: u.CompletionTokens},
		Duration: u.Duration,
	}

	if u.Error != "" {
		row.Outcome, row.Status, row.Error = OutcomeUpstreamError, 0, u.Error
	}

	return s.recordUsage(ctx, row)
}

// VideoLedger is the ledger of the video requests: each on the gateway key of the chat's running pi when it asked,
// as BotImages records an image (metered_images.go); a request of no chat is not recorded.
type VideoLedger struct {
	Gateway *Service
	Chats   ChatKeys
}

// KeyOf is the gateway key of a chat's running pi.
func (l VideoLedger) KeyOf(ctx context.Context, chatID string) (string, bool) {
	return chatKeyID(ctx, l.Gateway, l.Chats, chatID)
}

// Record records a video request.
func (l VideoLedger) Record(ctx context.Context, u videogen.Usage) error {
	return l.Gateway.RecordVideoCall(ctx, u)
}
