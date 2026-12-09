package agentapi_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Scenario (issue #2489): ToolUnavailability matches the tools each agent kind actually gets. A Bot gets
// generate_video, ask_bot, inbox_*, meeting_*, request_*, secret_* and treg_* when their backing services are wired
// (and "This service is not configured" when a service-backed family is not wired); a worker gets secret_* and treg_*
// when wired, and "This runtime does not get this tool" for Bot-only families.
func TestToolUnavailabilityMatchesBotAndWorkerTools(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	botOnly := []string{
		agenttool.ToolGenerateVideo,
		agenttool.ToolAskBot,
		agenttool.ToolChatSearch,
		agenttool.ToolRequestConnection,
		agenttool.ToolRequestSkill,
		agenttool.ToolRequestRepo,
		agenttool.ToolMeetingList,
		agenttool.ToolMeetingGet,
	}
	botOnly = append(botOnly, agenttool.InboxTools...)

	sharedService := []string{
		agenttool.ToolSecretList,
		agenttool.ToolSecretRead,
		agenttool.ToolTregCatalog,
		agenttool.ToolTregBalance,
		agenttool.ToolTregCall,
	}

	var configured *agentapi.Server

	newWorldWith(t, 0, func(s *agentapi.Server) {
		configured = s.WithVideoGeneration(fakeVideoGeneration{}).
			WithMeetings(recordedMeetings{}).
			WithSecrets(vaultOf{}, secretmask.New()).
			WithTreg(treg.New(treg.Config{Token: "trg_test_key"})) //nolint:gosec // Test token.
	})

	botGot := configured.ToolUnavailability(ctx, "")
	for _, name := range append(botOnly, sharedService...) {
		assert.NotContains(t, botGot, name, "Bot should have %s when services are configured", name)
	}

	workerGot := configured.ToolUnavailability(ctx, "claude")
	for _, name := range botOnly {
		assert.Equal(t, "This runtime does not get this tool", workerGot[name], "worker should not get %s", name)
	}

	for _, name := range sharedService {
		assert.NotContains(t, workerGot, name, "worker should have %s when services are configured", name)
	}

	var bare *agentapi.Server

	newWorldWith(t, 0, func(s *agentapi.Server) {
		bare = s
	})

	bareBot := bare.ToolUnavailability(ctx, "")
	for _, name := range []string{
		agenttool.ToolAskBot,
		agenttool.ToolChatSearch,
		agenttool.ToolRequestConnection,
		agenttool.ToolRequestSkill,
		agenttool.ToolRequestRepo,
	} {
		assert.NotContains(t, bareBot, name, "Bot should have %s without extra services", name)
	}

	for _, name := range agenttool.InboxTools {
		assert.NotContains(t, bareBot, name, "Bot should have %s without extra services", name)
	}

	for _, name := range append([]string{
		agenttool.ToolGenerateVideo,
		agenttool.ToolMeetingList,
		agenttool.ToolMeetingGet,
	}, sharedService...) {
		assert.Equal(t, "This service is not configured", bareBot[name], "Bot should see unconfigured for %s", name)
	}

	bareWorker := bare.ToolUnavailability(ctx, "claude")
	for _, name := range sharedService {
		assert.Equal(t, "This service is not configured", bareWorker[name], "worker should see unconfigured for %s", name)
	}
}
