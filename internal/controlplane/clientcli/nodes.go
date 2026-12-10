package clientcli

import (
	"context"
	"flag"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// A new token for a node over the client API (issue #2363): how a computer whose desktop app was reinstalled pairs
// again with the node of its name, from anywhere the owner is logged in, as `hypomnema nodes token add` does on the
// server.

func nodesCommands() []command {
	return []command{
		{
			name: "nodes token new", args: "<node>", min: 1, max: 1,
			summary: "one more token for a node, by its id or name; printed once (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("name", "cli", "what the token is for, as the node's token list shows it")
				jsonFlag(fs)
			},
			run: nodesTokenNew,
		},
	}
}

func nodesTokenNew(ctx context.Context, e *env, fs *flag.FlagSet) error {
	nodeID, err := nodeIDOf(ctx, e, fs.Arg(0))
	if err != nil {
		return err
	}

	resp, err := e.api.CreateNodeTokenWithResponse(ctx, nodeID, openapi.NewNodeToken{Name: str(fs, "name")})
	if err != nil {
		return fmt.Errorf("adding a node token: %w", err)
	}

	if resp.JSON201 == nil {
		return apiError("adding a node token", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON201, func() {
		e.printf("token %s (%s) of node %s\n", resp.JSON201.Name, resp.JSON201.Id, fs.Arg(0))
		e.printf("shown only now; put it in the node's configuration and nowhere else:\n%s\n", resp.JSON201.Token)
	})
}

// nodeIDOf is the id of the node an id or a name names; anything else is passed on as it is, for the API to answer.
func nodeIDOf(ctx context.Context, e *env, ref string) (string, error) {
	resp, err := e.api.ListNodesWithResponse(ctx)
	if err != nil {
		return "", fmt.Errorf("listing the nodes: %w", err)
	}

	if resp.JSON200 == nil {
		return "", apiError("listing the nodes", resp.StatusCode(), resp.JSONDefault)
	}

	for _, n := range resp.JSON200.Data {
		if n.Id == ref || n.Name == ref {
			return n.Id, nil
		}
	}

	return ref, nil
}
