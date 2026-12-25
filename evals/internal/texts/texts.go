// Package texts gives the evals the texts models read, imported from the repository and never copied (issue #945,
// design row 1): the worker prompt as the node builds it, the role profiles, the worker's own tools as its MCP server
// lists them, the coordinator skill as `hypomnema skills get` prints it, and the main Bot's rules, prompt and tools
// as the control plane builds them.
package texts

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/deploy/coordinator"
	"github.com/kl3inIT/hypomnema/deploy/profiles"
	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientcli"
	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/workertools"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Profile is a role profile of deploy/profiles, as the control plane applies it.
type Profile struct {
	Name         string `yaml:"name"`
	Description  string `yaml:"description"`
	Instructions string `yaml:"instructions"`
}

// LoadProfile reads the role profile name from deploy/profiles.
func LoadProfile(name string) (Profile, error) {
	raw, err := fs.ReadFile(profiles.Files, name+".yaml")
	if err != nil {
		return Profile{}, err
	}

	var p Profile
	if err := yaml.Unmarshal(raw, &p); err != nil {
		return Profile{}, fmt.Errorf("reading profile %s: %w", name, err)
	}

	return p, nil
}

// Repo is the repository every worker case works in: a made-up GitHub one, its names replaced (design row 2).
const (
	Repo   = "acme/widgets"
	TaskID = "tsk_evalcase"
)

// WorkerOffer is the offer of a role-routed Task of profile on Repo, with its profile's instruction, as the control
// plane sends it to a node (a repository token, so the control plane follows the pull request).
func WorkerOffer(profile, spec string) (nodeproto.Offer, error) {
	p, err := LoadProfile(profile)
	if err != nil {
		return nodeproto.Offer{}, err
	}

	return nodeproto.Offer{
		TaskID:      TaskID,
		Profile:     profile,
		RoleRouted:  true,
		Instruction: p.Instructions,
		Spec:        spec,
		Repo:        Repo,
		RepoKind:    "github",
		RepoHost:    "github.com",
		RepoToken:   "repository-token",
		Base:        "main",
		ModelKey:    "dispatch-key",
	}, nil
}

// WorkerPrompt is the worker's first message for the offer, as the node builds it (runner.Prompt).
func WorkerPrompt(o nodeproto.Offer) string {
	return WorkerPromptWithReviewInstructions(o, "")
}

// WorkerRecoveryPrompt is the worker's first message for the offer of a Dispatch that recovers its Task.
func WorkerRecoveryPrompt(o nodeproto.Offer) string {
	return runner.Prompt(statedb.Dispatch{ID: "dsp_evalcase", Offer: o, Accepted: &nodeproto.Accepted{Recovery: true}})
}

// WorkerPromptWithReviewInstructions renders a review with the repository files selected by the node.
func WorkerPromptWithReviewInstructions(o nodeproto.Offer, instructions string) string {
	return runner.Prompt(statedb.Dispatch{ID: "dsp_evalcase", Offer: o, ReviewInstructions: instructions})
}

// WorkerPromptStarted is WorkerPrompt for a worktree the node says started at start.
func WorkerPromptStarted(o nodeproto.Offer, start worktree.Start) string {
	return runner.Prompt(statedb.Dispatch{ID: "dsp_evalcase", Offer: o, WorktreeStart: start.String()})
}

// WorkerTools are the tools the worker's own MCP server lists (ask, finish, publish_branch), read from it over its
// protocol (workertools.Serve), as a worker's CLI reads them.
func WorkerTools(ctx context.Context, dir string) ([]evalkit.Tool, error) {
	if err := bridge.EnableQuestionParts(dir); err != nil {
		return nil, err
	}

	if err := bridge.EnablePublish(dir); err != nil {
		return nil, err
	}

	if err := bridge.EnablePublishPRBody(dir); err != nil {
		return nil, err
	}

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18",` +
		`"capabilities":{},"clientInfo":{"name":"evals","version":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}` + "\n")

	var out bytes.Buffer
	if err := workertools.Serve(ctx, in, &out, dir); err != nil {
		return nil, err
	}

	scanner := bufio.NewScanner(&out)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<22)

	for scanner.Scan() {
		var reply struct {
			ID     int `json:"id"`
			Result struct {
				Tools []struct {
					Name        string         `json:"name"`
					Description string         `json:"description"`
					InputSchema map[string]any `json:"inputSchema"`
				} `json:"tools"`
			} `json:"result"`
		}

		if err := json.Unmarshal(scanner.Bytes(), &reply); err != nil || reply.ID != 2 {
			continue
		}

		tools := make([]evalkit.Tool, 0, len(reply.Result.Tools))
		for _, t := range reply.Result.Tools {
			tools = append(tools, evalkit.Tool{Name: t.Name, Description: t.Description, Parameters: t.InputSchema})
		}

		return tools, nil
	}

	return nil, fmt.Errorf("the worker's tools server listed no tools: %s", out.String())
}

// Skill is what `hypomnema skills get <args>` prints, from this binary's skills (clientcli.Command, offline).
func Skill(ctx context.Context, tb testing.TB, args ...string) (string, error) {
	var out bytes.Buffer

	err := clientcli.Command(ctx, tb.TempDir(), append([]string{"skills", "get"}, args...), nil, &out)

	return out.String(), err
}

// BotRules are the rules every Bot's pi reads (deploy/coordinator/AGENTS.md).
func BotRules() (string, error) {
	raw, err := fs.ReadFile(coordinator.Files, "AGENTS.md")

	return string(raw), err
}

// References are the coordinator skill's references, by name.
func References(ctx context.Context, tb testing.TB) ([]string, error) {
	out, err := Skill(ctx, tb, "hypomnema-coordinator", "--references")
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(strings.Split(strings.TrimSpace(out), "\n"), func(s string) bool { return s == "" }), nil
}

// ReviewReference is the coordinator's review reference (references/review.md) as the reviewer is given it after its
// review spec. A reviewer the control plane starts is not given it today (deploy/profiles/reviewer.yaml:2 says the
// reference links to the profile, not the other way); the eval gives it so that the reference, which issue #945 names
// as the reviewer's text, is part of what it measures.
func ReviewReference(ctx context.Context, tb testing.TB) (string, error) {
	ref, err := Skill(ctx, tb, "hypomnema-coordinator", "--reference", "review")
	if err != nil {
		return "", err
	}

	return "## The coordinator's review reference (references/review.md)\n\n" + strings.TrimSpace(ref) + "\n", nil
}
