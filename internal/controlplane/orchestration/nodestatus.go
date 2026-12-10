package orchestration

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// A node's status trail (issue #2557): each drain, resume and removal is kept with who made it and why, and logged
// as event=node.status_changed, as Kubernetes records the actor of a cordon and Coder writes an audit row for each
// change.

// NodeActorKind is what kind of caller changed a node's status.
type NodeActorKind string

// The kinds of NodeActor.
const (
	// ActorUser: a user signed in to the web; ID is the user.
	ActorUser NodeActorKind = "user"
	// ActorKey: an owner's API token; ID is the token.
	ActorKey NodeActorKind = "key"
	// ActorBot: a Bot's token; ID is the Bot, Name its chat or Routine.
	ActorBot NodeActorKind = "bot"
	// ActorServer: the server's own `hypomnema nodes` command, run on the control plane's machine.
	ActorServer NodeActorKind = "server"
)

// NodeActor is who changed a node's status.
type NodeActor struct {
	Kind NodeActorKind
	ID   string
	Name string
}

// MaxNodeStatusReason bounds the reason given with a node's status change.
const MaxNodeStatusReason = 500

// NodeStatusChange is who asks for a node's status change and why.
type NodeStatusChange struct {
	Actor  NodeActor
	Reason string
}

// ByServer is a status change made by the server's own `hypomnema nodes` command.
func ByServer(reason string) NodeStatusChange {
	return NodeStatusChange{Actor: NodeActor{Kind: ActorServer, ID: "hypomnema nodes"}, Reason: reason}
}

// NodeStatusEntry is one status change of a node, as it was recorded.
type NodeStatusEntry struct {
	ID       int64
	NodeID   string
	NodeName string
	From     NodeStatus
	Status   NodeStatus
	Actor    NodeActor
	Reason   string
	At       time.Time
}

func (c NodeStatusChange) check() error {
	switch c.Actor.Kind {
	case ActorUser, ActorKey, ActorBot, ActorServer:
	default:
		return fmt.Errorf("%w: a node's status change names who makes it", ErrInvalid)
	}

	if c.Actor.ID == "" {
		return fmt.Errorf("%w: a node's status change names who makes it", ErrInvalid)
	}

	if utf8.RuneCountInString(c.Reason) > MaxNodeStatusReason {
		return fmt.Errorf("%w: a reason is at most %d characters", ErrInvalid, MaxNodeStatusReason)
	}

	return nil
}

// recordNodeStatus keeps the change of node from its status to status, in the transaction that makes it. A change
// that leaves the status as it was, such as draining a drained node, is not kept: nothing changed.
func recordNodeStatus(ctx context.Context, q *store.Queries, now int64, node store.Node, status NodeStatus,
	c NodeStatusChange,
) (NodeStatusEntry, error) {
	c.Reason = strings.TrimSpace(c.Reason)
	if err := c.check(); err != nil {
		return NodeStatusEntry{}, err
	}

	if NodeStatus(node.Status) == status {
		return NodeStatusEntry{}, nil
	}

	if err := q.InsertNodeStatusChange(ctx, store.InsertNodeStatusChangeParams{
		NodeID: node.ID, FromStatus: node.Status, Status: string(status), ActorKind: string(c.Actor.Kind),
		Actor: c.Actor.ID, ActorName: c.Actor.Name, Reason: c.Reason, Now: now,
	}); err != nil {
		return NodeStatusEntry{}, fmt.Errorf("recording the status change of node %s: %w", node.ID, err)
	}

	return NodeStatusEntry{
		NodeID: node.ID, NodeName: node.Name, From: NodeStatus(node.Status), Status: status, Actor: c.Actor,
		Reason: c.Reason, At: time.UnixMilli(now),
	}, nil
}

// WithNodeStatusLog sets the logger a node's status change is written to (event=node.status_changed); without one
// it is only kept.
func (s *Service) WithNodeStatusLog(l *slog.Logger) *Service {
	s.nodeStatusLog = l

	return s
}

func (s *Service) logNodeStatus(ctx context.Context, e NodeStatusEntry) {
	if s.nodeStatusLog == nil || e.NodeID == "" {
		return
	}

	s.nodeStatusLog.InfoContext(ctx, "a node's status changed", slog.String("event", "node.status_changed"),
		slog.String("node_id", e.NodeID), slog.String("node", e.NodeName), slog.String("from", string(e.From)),
		slog.String("status", string(e.Status)), slog.String("actor_kind", string(e.Actor.Kind)),
		slog.String("actor", e.Actor.ID), slog.String("actor_name", e.Actor.Name), slog.String("reason", e.Reason))
}

// maxNodeStatusChanges is how many of a node's latest status changes are read.
const maxNodeStatusChanges = 50

// NodeStatusChanges returns a node's latest status changes, newest first.
func (s *Service) NodeStatusChanges(ctx context.Context, nodeID string) ([]NodeStatusEntry, error) {
	q := s.read()

	node, err := q.GetNode(ctx, nodeID)
	if err != nil {
		return nil, notFound(err, "node", nodeID)
	}

	rows, err := q.ListNodeStatusChanges(ctx, store.ListNodeStatusChangesParams{
		NodeID: nodeID, Lim: maxNodeStatusChanges,
	})
	if err != nil {
		return nil, fmt.Errorf("reading the status changes of node %s: %w", nodeID, err)
	}

	out := make([]NodeStatusEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, NodeStatusEntry{
			ID: r.ID, NodeID: r.NodeID, NodeName: node.Name, From: NodeStatus(r.FromStatus),
			Status: NodeStatus(r.Status), Actor: NodeActor{Kind: NodeActorKind(r.ActorKind), ID: r.Actor,
				Name: r.ActorName}, Reason: r.Reason, At: time.UnixMilli(r.CreatedAt),
		})
	}

	return out, nil
}
