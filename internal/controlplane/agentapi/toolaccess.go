package agentapi

import (
	"context"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// ToolUnavailability reports the agent-kind and service limits independent of presets and Connections.
// An empty runtime describes a Bot. A worker's Run supplies its Connections separately.
func (s *Server) ToolUnavailability(ctx context.Context, runtime string) map[string]string {
	a := agent{chatID: anyChat, bot: anyChat}
	named := botChatTools
	if runtime != "" {
		a = agent{dispatchID: "profile"}
		named = toolsOf[runtime]
	}

	named = s.withModuleTools(named)
	gateway := s.configuredGatewayTools(ctx, named)
	result := make(map[string]string)
	var phone []string

	if s.device != nil {
		if tools, err := s.device.Tools(ctx); err == nil {
			for _, tool := range tools {
				phone = append(phone, tool.Name)
			}
		}
	}

	for _, family := range agenttool.ToolFamilies {
		for _, name := range family.Tools {
			reason := "This service is not configured"
			switch family.Name {
			case "memory", "artifacts", "routines":
				continue
			case "chats":
				if searchesChats(a) {
					continue
				}
				reason = "This runtime does not get this tool"
			case "transcripts":
				if readsTaskTranscripts(a) {
					continue
				}
				reason = "This runtime does not get this tool"
			case "requests":
				if asksConnections(a) {
					continue
				}
				reason = "This runtime does not get this tool"
			case "inbox":
				if keepsInbox(a) {
					continue
				}
				reason = "This runtime does not get this tool"
			case "bots":
				if asksBots(a) {
					continue
				}
				reason = "This runtime does not get this tool"
			case "meetings":
				if s.readsMeetings(a) {
					continue
				}
				if a.dispatchID != "" {
					reason = "This runtime does not get this tool"
				}
			case "secrets":
				if s.readsSecrets(a) {
					continue
				}
			case "treg":
				if s.hasTregTools(ctx, a) {
					continue
				}
			case "superset":
				if s.relay != nil {
					continue
				}
			case "whatsapp", "zalo", "telegram":
				if s.messaging != nil {
					continue
				}
			case "browser":
				if s.hasBrowser(a) {
					continue
				}
			case "nodes":
				if s.hasNodeTools(a) {
					continue
				}
			case "phone":
				if slices.Contains(phone, name) {
					continue
				}
				reason = "No node holds a phone"
			default:
				if slices.Contains(gateway, name) {
					continue
				}
				if !slices.Contains(named, name) {
					reason = "This runtime does not get this tool"
				}
			}

			result[name] = reason
		}
	}

	return result
}
