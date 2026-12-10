package clientapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/machines"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// ListNodes returns the nodes.
func (s *Server) ListNodes(ctx context.Context, _ openapi.ListNodesRequestObject,
) (openapi.ListNodesResponseObject, error) {
	nodes, err := s.svc.ListNodes(ctx)
	if err != nil {
		return nil, err
	}

	out := openapi.ListNodes200JSONResponse{Data: make([]openapi.Node, 0, len(nodes))}
	for _, n := range nodes {
		out.Data = append(out.Data, toNode(n))
	}

	return out, nil
}

// CreateNode adds a node and answers with its first token, shown only here.
func (s *Server) CreateNode(ctx context.Context, req openapi.CreateNodeRequestObject,
) (openapi.CreateNodeResponseObject, error) {
	if provider := val(req.Body.Provider); provider != "" {
		return s.createMachine(ctx, provider, req.Body)
	}

	if val(req.Body.Region) != "" || val(req.Body.Size) != "" || val(req.Body.Device) != "" {
		return nil, fmt.Errorf("%w: a region, a size or a device needs a provider", orchestration.ErrInvalid)
	}

	n, token, err := s.svc.AddNodeWith(ctx, orchestration.NewNode{
		Name: req.Body.Name, MaxDispatches: val(req.Body.MaxDispatches), NamedOnly: val(req.Body.NamedOnly),
	})
	if err != nil {
		return nil, err
	}

	return openapi.CreateNode201JSONResponse{Node: toNode(n), Token: &token}, nil
}

// CreateNodeToken gives a node one more token, shown only here: a desktop app reinstalled on a computer pairs again
// with the node of its name (issue #2363), as `hypomnema nodes token add` does on the server.
func (s *Server) CreateNodeToken(ctx context.Context, req openapi.CreateNodeTokenRequestObject,
) (openapi.CreateNodeTokenResponseObject, error) {
	t, token, err := s.svc.AddNodeToken(ctx, req.NodeId, req.Body.Name)
	if err != nil {
		return nil, err
	}

	return openapi.CreateNodeToken201JSONResponse{Id: t.ID, Name: t.Name, Token: token}, nil
}

// createMachine asks a provider for the node's machine. When the provider
// refuses after the node was recorded, the node is answered as it is listed:
// failed, with the reason.
func (s *Server) createMachine(ctx context.Context, provider string, body *openapi.NewNode,
) (openapi.CreateNodeResponseObject, error) {
	if s.machines == nil {
		return nil, fmt.Errorf("%w: this control plane creates no machines", orchestration.ErrInvalid)
	}

	n, err := s.machines.Create(ctx, machines.NewMachine{
		Name: body.Name, Provider: provider, Region: val(body.Region), Size: val(body.Size),
		MaxDispatches: val(body.MaxDispatches), NamedOnly: val(body.NamedOnly), Device: string(val(body.Device)),
	})
	if err != nil && n.Machine == nil {
		return nil, err
	}

	return openapi.CreateNode201JSONResponse{Node: toNode(n)}, nil
}

// StopNodeMachine turns a provider's machine off.
func (s *Server) StopNodeMachine(ctx context.Context, req openapi.StopNodeMachineRequestObject,
) (openapi.StopNodeMachineResponseObject, error) {
	n, err := s.power(ctx, req.NodeId, false)
	if err != nil {
		return nil, err
	}

	return openapi.StopNodeMachine200JSONResponse(toNode(n)), nil
}

// StartNodeMachine turns a stopped machine on.
func (s *Server) StartNodeMachine(ctx context.Context, req openapi.StartNodeMachineRequestObject,
) (openapi.StartNodeMachineResponseObject, error) {
	n, err := s.power(ctx, req.NodeId, true)
	if err != nil {
		return nil, err
	}

	return openapi.StartNodeMachine200JSONResponse(toNode(n)), nil
}

// power stops or starts a machine. When the change was recorded and the
// provider did not act yet, the node is answered as it is: between the two,
// with the reason.
func (s *Server) power(ctx context.Context, nodeID string, on bool) (orchestration.Node, error) {
	if s.machines == nil {
		return orchestration.Node{}, fmt.Errorf("%w: this control plane creates no machines", orchestration.ErrInvalid)
	}

	change := s.machines.Stop
	if on {
		change = s.machines.Start
	}

	n, err := change(ctx, nodeID)
	if err != nil && n.Machine == nil {
		return orchestration.Node{}, err
	}

	return n, nil
}

// ListMachineProviders returns the machine providers, which hold no secret,
// each with how many machines it has.
func (s *Server) ListMachineProviders(ctx context.Context, _ openapi.ListMachineProvidersRequestObject,
) (openapi.ListMachineProvidersResponseObject, error) {
	providers, err := s.svc.ListMachineProviders(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]openapi.MachineProvider, 0, len(providers))

	for _, p := range providers {
		nodes, err := s.svc.ListMachinesOfProvider(ctx, p.ID)
		if err != nil {
			return nil, err
		}

		out = append(out, openapi.MachineProvider{
			Id: p.ID, Name: p.Name, Kind: openapi.MachineProviderKind(p.Kind), Region: p.Region, Size: p.Size,
			MaxMachines: p.MaxMachines, Machines: len(nodes),
		})
	}

	return openapi.ListMachineProviders200JSONResponse{Data: out}, nil
}

// UpdateNode renames a node, or changes its cap, its reserve (issue #731) or whether it takes only Tasks that name it
// (issue #2297).
func (s *Server) UpdateNode(ctx context.Context, req openapi.UpdateNodeRequestObject,
) (openapi.UpdateNodeResponseObject, error) {
	if req.Body.Name == nil && req.Body.MaxDispatches == nil && req.Body.Reserved == nil && req.Body.NamedOnly == nil {
		return nil, fmt.Errorf("%w: name a node's new name, cap, reserve or named_only", orchestration.ErrInvalid)
	}

	// One change, checked whole before anything is written (PR #759).
	change := orchestration.NodeChange{Name: req.Body.Name, MaxDispatches: req.Body.MaxDispatches,
		NamedOnly: req.Body.NamedOnly}
	if r := req.Body.Reserved; r != nil {
		change.ReservedCPUMillis, change.ReservedMemoryBytes = &r.CpuMillis, &r.MemoryBytes
	}

	n, err := s.svc.UpdateNode(ctx, req.NodeId, change)
	if err != nil {
		return nil, err
	}

	return openapi.UpdateNode200JSONResponse(toNode(n)), nil
}

// RemoveNode takes a node out of the registry.
func (s *Server) RemoveNode(ctx context.Context, req openapi.RemoveNodeRequestObject,
) (openapi.RemoveNodeResponseObject, error) {
	remove := s.svc.RemoveNode
	if s.machines != nil {
		remove = s.machines.Remove
	}

	if err := remove(ctx, req.NodeId, statusChange(ctx, req.Params.Reason)); err != nil {
		return nil, err
	}

	return openapi.RemoveNode204Response{}, nil
}

// DrainNode stops new work on a node.
func (s *Server) DrainNode(ctx context.Context, req openapi.DrainNodeRequestObject,
) (openapi.DrainNodeResponseObject, error) {
	if err := s.svc.DrainNode(ctx, req.NodeId, statusChange(ctx, reasonOf(req.Body))); err != nil {
		return nil, err
	}

	n, err := s.svc.GetNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	return openapi.DrainNode200JSONResponse(toNode(n)), nil
}

// ResumeNode lets a node take new work again. A Bot resumes one only with the owner's approval (issue #2557).
func (s *Server) ResumeNode(ctx context.Context, req openapi.ResumeNodeRequestObject,
) (openapi.ResumeNodeResponseObject, error) {
	change := statusChange(ctx, reasonOf(req.Body))

	if tok := principal(ctx); tok.Kind == bearertoken.Bot {
		if err := s.approveBotResume(ctx, tok, req.NodeId, change.Reason); err != nil {
			return nil, err
		}
	}

	if err := s.svc.ResumeNode(ctx, req.NodeId, change); err != nil {
		return nil, err
	}

	n, err := s.svc.GetNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	return openapi.ResumeNode200JSONResponse(toNode(n)), nil
}

// The Approval a Bot's resume of a node asks for: not a Connection's action, so it is named by the control plane's
// own integration, as an act's Approval is named by its Connection (serviceproxy.Act).
const (
	nodeApprovalIntegration = "hypomnema"
	nodeApprovalLabel       = "nodes"
	nodeResumeAction        = "nodes.resume"
)

// approveBotResume lets a Bot's resume of a node through only once the owner approved it on its card in the Bot's
// chat (issue #2557; the owner, 2026-12-10: any node, whoever drained it). Until then the call is refused, as a
// held request of a Connection is (serviceproxy's waitingMessage), and the Bot is woken when he answers.
func (s *Server) approveBotResume(ctx context.Context, tok orchestration.Token, nodeID, reason string) error {
	if tok.Chat == "" {
		return fmt.Errorf("%w: a Bot resumes a node from its chat, where the owner approves it", errForbidden)
	}

	n, err := s.svc.GetNode(ctx, nodeID)
	if err != nil {
		return err
	}

	fields := []orchestration.Field{{Label: "Node", Value: n.Name}, {Label: "Status", Value: string(n.Status)}}
	if reason != "" {
		fields = append(fields, orchestration.Field{Label: "Reason", Value: reason})
	}

	hash := sha256.Sum256([]byte(nodeResumeAction + "\x00" + n.ID))
	title := "Resume node " + n.Name

	approval, granted, err := s.svc.AskApproval(ctx, orchestration.NewApproval{
		Integration: nodeApprovalIntegration, Label: nodeApprovalLabel, Action: nodeResumeAction,
		ActionName: "Resume a node", ChatID: tok.Chat, AskedBy: "pi", Title: title, Payload: fields,
		MatchHash: hex.EncodeToString(hash[:]),
	})
	if err != nil {
		return err
	}

	if granted {
		return nil
	}

	return fmt.Errorf("%w: waiting for the owner's approval (%s): %q was NOT done. Tell the owner in one line that "+
		"it waits for his approval in this chat, then end your turn. You are woken when he answers; then run the "+
		"same command again, unchanged", errForbidden, approval.ID, title)
}

// statusChange is a node's status change as the request's caller makes it: a user signed in to the web, an owner's
// token, or a Bot's.
func statusChange(ctx context.Context, reason *string) orchestration.NodeStatusChange {
	tok := principal(ctx)

	actor := orchestration.NodeActor{Kind: orchestration.ActorKey, ID: tok.ID, Name: tok.Name}

	switch {
	case tok.Kind == bearertoken.Bot:
		actor = orchestration.NodeActor{Kind: orchestration.ActorBot, ID: tok.Bot, Name: callerName(tok)}
	case callerOf(ctx).sessionID != "":
		actor.Kind = orchestration.ActorUser
	}

	return orchestration.NodeStatusChange{Actor: actor, Reason: val(reason)}
}

func reasonOf(body *openapi.NodeStatusRequest) *string {
	if body == nil {
		return nil
	}

	return body.Reason
}

// ListNodeStatusChanges returns a node's status trail (issue #2557).
func (s *Server) ListNodeStatusChanges(ctx context.Context, req openapi.ListNodeStatusChangesRequestObject,
) (openapi.ListNodeStatusChangesResponseObject, error) {
	changes, err := s.svc.NodeStatusChanges(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	out := openapi.ListNodeStatusChanges200JSONResponse{Data: make([]openapi.NodeStatusChange, 0, len(changes))}
	for _, c := range changes {
		out.Data = append(out.Data, openapi.NodeStatusChange{
			Id: c.ID, From: string(c.From), Status: string(c.Status),
			ActorKind: string(c.Actor.Kind), Actor: c.Actor.ID, ActorName: opt(c.Actor.Name),
			Reason: c.Reason, CreatedAt: c.At,
		})
	}

	return out, nil
}
