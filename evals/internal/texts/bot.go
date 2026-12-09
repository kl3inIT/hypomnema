package texts

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientcli"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Persona is a Bot's own part of its prompt, which the owner writes and which lives in the control plane's database,
// not in the repository: its instructions and its memories.
type Persona struct {
	Name         string
	Instructions string
	Memory       []string
	OwnerMemory  []string
	// Prompt, when set, is the Bot's real part as `hypomnema bots prompt` prints it, played in place of what the
	// fields above build: a live run reads it from the control plane, so the persona is measured too.
	Prompt string
}

// Hypo stands in for the main Bot's persona in CI. The owner's own lives in the control plane's database and stays
// private, out of the repository; a live run reads it (Persona.Prompt).
var Hypo = Persona{
	Name: "Hypo",
	Instructions: "You are Hypo, the owner's assistant. Answer in the owner's language, short and plain, answer first. " +
		"Coordinate coding work through Hypomnema; do day-to-day work yourself.",
	Memory: []string{
		"The owner's repositories are on GitHub under acme; acme/widgets is the main one.",
		"Reports go to the owner's Zalo chat unless he asks otherwise.",
	},
	OwnerMemory: []string{"The owner prefers one recommendation, not a list of options."},
}

// MainBot is the prompt the main Bot's pi is given after pi's own (the rules every Bot reads, then what `hypomnema
// bots prompt` prints for it), and the tools the control plane lists for its main chat, built by an in-process
// control plane whose main Bot has persona and the owner's Zalo and WhatsApp on.
func MainBot(tb testing.TB, persona Persona) (string, []evalkit.Tool, error) {
	tb.Helper()

	ctx := tb.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(tb, orchestration.Migrate)})
	if err != nil {
		return "", nil, err
	}

	tb.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	for _, integration := range []string{"zalo", "whatsapp"} {
		if _, err := svc.SaveServiceConnection(ctx, orchestration.Connection{
			Integration: integration, Label: "main", Secret: "eval-" + integration,
		}, nil); err != nil {
			return "", nil, err
		}

		if _, err := svc.SetConnectionChats(ctx, integration, "main", true); err != nil {
			return "", nil, err
		}
	}

	bot, err := svc.GetBot(ctx, orchestration.DefaultBotID)
	if err != nil {
		return "", nil, err
	}

	if persona.Name != "" {
		bot.Name, bot.Instructions = persona.Name, persona.Instructions
	}

	if bot, err = svc.PutBot(ctx, bot); err != nil {
		return "", nil, err
	}

	chat, _, err := svc.OpenMainChat(ctx, bot.ID, "", "", orchestration.ChatModel{})
	if err != nil {
		return "", nil, err
	}

	if _, _, err := svc.AddToken(ctx, "pi", bearertoken.Coordinator); err != nil {
		return "", nil, err
	}

	token, err := svc.AddBotToken(ctx, "pi", chat.ID, bot.ID)
	if err != nil {
		return "", nil, err
	}

	api := agentapi.New(svc, func(context.Context, string, string) (agentapi.Token, error) {
		return agentapi.Token{AccessToken: "eval", ExpiresAt: time.Now().Add(time.Hour)}, nil
	}, slog.New(slog.DiscardHandler)).WithWeb(noWeb{}).WithMessaging(noMessaging{}).WithJudge(noJudge{})

	mux := http.NewServeMux()
	api.Register(mux)

	srv := httptest.NewServer(mux)
	tb.Cleanup(srv.Close)

	tools, err := listTools(ctx, srv, token)
	if err != nil {
		return "", nil, err
	}

	rules, err := BotRules()
	if err != nil {
		return "", nil, err
	}

	if persona.Prompt != "" {
		return rules + "\n\n" + persona.Prompt, tools, nil
	}

	appendix := clientcli.FormatBotPrompt(clientcli.BotPromptInput{
		Tools:              api.BotTools(ctx, bot),
		ID:                 bot.ID,
		Name:               persona.Name,
		Main:               true,
		Instructions:       persona.Instructions,
		MemoryEntries:      persona.Memory,
		MemoryLimit:        2200,
		OwnerMemoryEntries: persona.OwnerMemory,
		OwnerMemoryLimit:   1375,
	})

	return rules + "\n\n" + appendix, tools, nil
}

func listTools(ctx context.Context, srv *httptest.Server, token string) ([]evalkit.Tool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+agenttool.PathTools, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := srv.Client().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var list agenttool.BrowserToolList
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}

	out := make([]evalkit.Tool, 0, len(list.Data))

	for _, t := range list.Data {
		var params map[string]any
		if err := json.Unmarshal(t.InputSchema, &params); err != nil {
			return nil, err
		}

		out = append(out, evalkit.Tool{Name: t.Name, Description: t.Description, Parameters: params})
	}

	return out, nil
}

// noWeb, noMessaging and noJudge only make the control plane list the web's and the messaging services' tools: the
// eval answers their calls with the case's scripted results and never runs them.
type noWeb struct{}

func (noWeb) Search(context.Context, agentapi.Who, string, int, string) (websearch.Answer, error) {
	return websearch.Answer{}, nil
}

func (noWeb) Fetch(context.Context, agentapi.Who, string) (websearch.Page, error) {
	return websearch.Page{}, nil
}

type noMessaging struct{}

func (noMessaging) Chats(context.Context, string, string, int) ([]messaging.Chat, error) {
	return nil, nil
}

func (noMessaging) Messages(context.Context, string, string, messaging.Query) ([]messaging.Message, error) {
	return nil, nil
}

func (noMessaging) Media(context.Context, string, string, string, string) (messaging.Media, error) {
	return messaging.Media{}, nil
}

func (noMessaging) Backfill(context.Context, string, string, string, int) (messaging.Backfilled, error) {
	return messaging.Backfilled{}, nil
}

func (noMessaging) Send(context.Context, string, string, messaging.Outgoing) (messaging.Message, error) {
	return messaging.Message{}, nil
}

func (noMessaging) AccountID(context.Context, string, string) (string, error) { return "", nil }

type noJudge struct{}

func (noJudge) Judge(context.Context, serviceproxy.Act) error { return nil }
