package texts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/internal/controlplane"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientcli"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/module"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/skillpack"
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
	// Input, when set, is the Bot's real data as `hypomnema bots prompt --json` prints it, played in place of the
	// fields above: a live run reads it from the control plane, so the persona is measured too, and renders it with
	// this checkout's clientcli.FormatBotPrompt and control plane's tools.
	Input *clientcli.BotPromptInput
}

// PersonaOf is the persona of what `hypomnema bots prompt --json` printed.
func PersonaOf(raw []byte) (Persona, error) {
	var in clientcli.BotPromptInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return Persona{}, fmt.Errorf("decoding the Bot's persona: %w", err)
	}

	return Persona{Input: &in}, nil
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

	if persona.Input != nil && persona.Input.Name != "" {
		bot.Name, bot.Instructions = persona.Input.Name, persona.Input.Instructions
	} else if persona.Name != "" {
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

	sk, err := tregSkill()
	if err != nil {
		return "", nil, err
	}

	if _, err := svc.PublishBuiltinSkills(ctx, []skillpack.Skill{sk}, orchestration.SkillBuiltin+":eval"); err != nil {
		return "", nil, err
	}

	api := agentapi.New(svc, func(context.Context, string, string) (agentapi.Token, error) {
		return agentapi.Token{AccessToken: "eval", ExpiresAt: time.Now().Add(time.Hour)}, nil
	}, slog.New(slog.DiscardHandler)).WithWeb(noWeb{}).WithMessaging(noMessaging{}).WithJudge(noJudge{}).
		WithVideoGeneration(noVideo{})
	controlplane.WireTreg(svc, api, noTreg{})

	if err := withModules(tb, api, module.Host{DB: db}); err != nil {
		return "", nil, err
	}

	mux := http.NewServeMux()
	api.Register(mux)

	srv := httptest.NewServer(mux)
	tb.Cleanup(srv.Close)

	tools, err := listTools(ctx, srv, token)
	if err != nil {
		return "", nil, err
	}

	skills, err := svc.BotSkills(ctx, bot.ID)
	if err != nil {
		return "", nil, err
	}

	if slices.ContainsFunc(skills, func(s nodeproto.Skill) bool { return s.Name == tregSkillName }) {
		t, err := skillTool()
		if err != nil {
			return "", nil, err
		}

		tools = append(tools, t)
	}

	rules, err := BotRules()
	if err != nil {
		return "", nil, err
	}

	if persona.Input != nil {
		in := *persona.Input
		in.Tools, in.ID, in.Main, in.Group = api.BotTools(ctx, bot), bot.ID, true, false

		return rules + "\n\n" + clientcli.FormatBotPrompt(in), tools, nil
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

// withModules lists the tools of the control plane's modules, opened over host's database alone; a case scripts their
// answers. A module's evals/world.sql is what the owner set of it in the eval's scene.
func withModules(tb testing.TB, api *agentapi.Server, host module.Host) error {
	_, file, _, _ := runtime.Caller(0)
	modules := os.DirFS(filepath.Join(filepath.Dir(file), "../../../internal/controlplane/modules"))

	worlds, err := fs.Glob(modules, "*/evals/world.sql")
	for _, name := range worlds {
		world, readErr := fs.ReadFile(modules, name)
		_, execErr := host.DB.ExecContext(tb.Context(), string(world))
		err = errors.Join(err, readErr, execErr)
	}

	host.Logger, host.DataDir, host.Treg = slog.New(slog.DiscardHandler), tb.TempDir(), treg.New(treg.Config{})
	host.Getenv = func(string) string { return "0" } // The modules install nothing.
	host.Service = func(string) any { return nil }

	for _, m := range controlplane.Modules() {
		parts, openErr := m.Open(tb.Context(), host)
		err = errors.Join(err, openErr)

		api.WithModuleTools(parts.Tools...)
	}

	return err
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

// noVideo lists generate_video, which a main Bot has where the owner keeps a video provider (issue #2570); a case
// scripts its answer.
type noVideo struct{}

func (noVideo) Generate(context.Context, videogen.Request) (videogen.Job, error) {
	return videogen.Job{}, nil
}

// noTreg lists the treg_* tools, which a main Bot has where the owner keeps a treg key (issue #3057); a case scripts
// their answers.
type noTreg struct{}

func (noTreg) Enabled(context.Context) bool { return true }

func (noTreg) SearchCatalog(context.Context, string, int, bool) (treg.Answer, error) {
	return treg.Answer{}, nil
}

func (noTreg) GetEndpoint(context.Context, string) (treg.Answer, error) { return treg.Answer{}, nil }

func (noTreg) Balance(context.Context) (treg.Answer, error) { return treg.Answer{}, nil }

func (noTreg) Call(context.Context, treg.CallRequest) (treg.Answer, error) { return treg.Answer{}, nil }
