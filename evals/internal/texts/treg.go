package texts

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/internal/controlplane"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientcli"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/skillpack"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const tregSkillName = "treg-research"

func tregSkill() (skillpack.Skill, error) {
	skills, err := clientcli.StoreSkills()
	if err != nil {
		return skillpack.Skill{}, err
	}

	i := slices.IndexFunc(skills, func(s skillpack.Skill) bool { return s.Name == tregSkillName })
	if i < 0 {
		return skillpack.Skill{}, errors.New("the binary ships no " + tregSkillName + " skill")
	}

	return skills[i], nil
}

// TregSkillText is the treg-research skill's SKILL.md, which an agent given it reads.
func TregSkillText() (string, error) {
	sk, err := tregSkill()
	if err != nil {
		return "", err
	}

	for _, f := range sk.Files {
		if f.Path == "SKILL.md" {
			return string(f.Data), nil
		}
	}

	return "", fs.ErrNotExist
}

// skillTool stands for a runtime's skill listing and loader, which are not Hypomnema's text: its name and the
// skill's description, which is. A case answers its call with TregSkillText.
func skillTool() (evalkit.Tool, error) {
	sk, err := tregSkill()
	if err != nil {
		return evalkit.Tool{}, err
	}

	return evalkit.Tool{
		Name: "skill",
		Description: "Load a skill's instructions before a task its description matches. Skills:\n- " + sk.Name +
			": " + sk.Description,
		Parameters: object(map[string]any{"name": str("The skill's name.")}, "name"),
	}, nil
}

// TregWorker is what a worker of the implementer role gets from a control plane with a treg key: the tools its
// "Tools" block is built from, those its tools server lists, and, when it is given the treg-research skill, the
// skill's listing.
func TregWorker(ctx context.Context, tb testing.TB) ([]string, []evalkit.Tool, error) {
	tb.Helper()

	svc, api, closeDB, err := tregControlPlane(ctx, filepath.Join(tb.TempDir(), "hypomnema.db"))
	if err != nil {
		return nil, nil, err
	}

	defer closeDB()

	if _, err := svc.Profiles().ApplyProvider(ctx, "",
		"name: gateway\nkind: model_gateway\nmodels: [claude-opus-5-5]\n"); err != nil {
		return nil, nil, err
	}

	if _, _, err := svc.Profiles().ApplyProfile(ctx, "", "name: researcher\ndescription: d\nruntime: claude\n"+
		"model: {provider: gateway, name: claude-opus-5-5}\n"); err != nil {
		return nil, nil, err
	}

	node, _, err := svc.AddNode(ctx, "evalnode", 1)
	if err != nil {
		return nil, nil, err
	}

	err = errors.Join(
		svc.NodeHello(ctx, node.ID, orchestration.Hello{WorktreeRoot: "/srv/wt", Runtimes: []orchestration.RuntimeInfo{
			{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "1.0.0"},
		}}),
		svc.NodeHeartbeat(ctx, node.ID))
	if err != nil {
		return nil, nil, err
	}

	run, err := svc.CreateRun(ctx, orchestration.NewRun{Objective: "research", CreatedBy: "owner"})
	if err != nil {
		return nil, nil, err
	}

	if _, err := svc.CreateTasks(ctx, run.ID, []orchestration.NewTask{
		{Ref: "a", Profile: "researcher", Spec: "research"},
	}); err != nil {
		return nil, nil, err
	}

	if _, err := svc.Schedule(ctx); err != nil {
		return nil, nil, err
	}

	pending, err := svc.NodePending(ctx, node.ID)
	if err != nil || len(pending.Offers) != 1 {
		return nil, nil, errors.Join(err, errors.New("no offer"))
	}

	offer := pending.Offers[0]

	key, err := svc.AddAgentSession(ctx, offer.DispatchID, offer.Uses)
	if err != nil {
		return nil, nil, err
	}

	mux := http.NewServeMux()
	api.Register(mux)

	srv := httptest.NewServer(mux)
	defer srv.Close()

	tools, err := listTools(ctx, srv, key)
	if err != nil {
		return nil, nil, err
	}

	if slices.ContainsFunc(offer.Skills, func(s nodeproto.Skill) bool { return s.Name == tregSkillName }) {
		t, err := skillTool()
		if err != nil {
			return nil, nil, err
		}

		tools = append(tools, t)
	}

	return api.WorkerTools(ctx, offer.DispatchID, key), tools, nil
}

func tregControlPlane(ctx context.Context, path string) (*orchestration.Service, *agentapi.Server, func(), error) {
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: path})
	if err != nil {
		return nil, nil, nil, err
	}

	closeDB := func() { _ = db.Close() }
	built := false

	defer func() {
		if !built {
			closeDB()
		}
	}()

	if err := orchestration.Migrate(ctx, db); err != nil {
		return nil, nil, nil, err
	}

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	sk, err := tregSkill()
	if err != nil {
		return nil, nil, nil, err
	}

	if _, err := svc.PublishBuiltinSkills(ctx, []skillpack.Skill{sk}, orchestration.SkillBuiltin+":eval"); err != nil {
		return nil, nil, nil, err
	}

	api := agentapi.New(svc, nil, slog.New(slog.DiscardHandler)).WithWeb(noWeb{}).
		WithRuntimes(func(context.Context, string) (string, error) { return "claude", nil })
	controlplane.WireTreg(svc, api, noTreg{})

	built = true

	return svc, api, closeDB, nil
}
