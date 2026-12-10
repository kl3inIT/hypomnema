package clientapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (issue #2557): a Bot asks to resume a node the owner drained. The first ask is refused and leaves an
// Approval card in the Bot's chat; asking again before the owner answers is the same card. Once he approves it, the
// same call resumes the node, and the trail names the Bot and its reason. Approved once, it is used: the Bot's next
// resume asks again. A user signed in to the web is recorded as a user, not a key.
func TestABotResumesANodeOnlyWithTheOwnersApproval(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.srv.WithApprovals(deciding{w.svc})
	ctx := t.Context()
	owner, _ := w.token("web", bearertoken.Owner)
	w.token("pi-coordinator", bearertoken.Coordinator)

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	node, _, err := w.svc.AddNode(ctx, "aioffice-serving", 0)
	require.NoError(t, err)
	require.NoError(t, w.svc.DrainNode(ctx, node.ID, orchestration.ByServer("hung")))

	pi := w.piToken("pi-coordinator", chat.ID, orchestration.DefaultBotID)
	why := openapi.NodeStatusRequest{Reason: ptr("the owner asked for more workers")}

	refused, err := pi.ResumeNodeWithResponse(ctx, node.ID, why)
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, refused.Body, refused.StatusCode(), http.StatusForbidden))
	assert.Contains(t, string(refused.Body), "waiting for the owner's approval")

	again, err := pi.ResumeNodeWithResponse(ctx, node.ID, why)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, again.StatusCode())

	still, err := w.svc.GetNode(ctx, node.ID)
	require.NoError(t, err)
	assert.Equal(t, orchestration.NodeDrained, still.Status, "nothing resumes it before the owner answers")

	pending, err := w.svc.ListApprovals(ctx, orchestration.ApprovalFilter{
		Status: orchestration.ApprovalPending, ChatID: chat.ID,
	})
	require.NoError(t, err)
	require.Len(t, pending, 1, "one card, however often the Bot asks")
	assert.Equal(t, "Resume node aioffice-serving", pending[0].Title)

	decided, err := owner.DecideApprovalWithResponse(ctx, pending[0].ID,
		openapi.DecideApprovalJSONRequestBody{Decision: openapi.Approve})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, decided.StatusCode(), string(decided.Body))

	resumed, err := pi.ResumeNodeWithResponse(ctx, node.ID, why)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resumed.StatusCode(), string(resumed.Body))
	assert.Equal(t, openapi.NodeStatusActive, resumed.JSON200.Status)

	trail, err := w.svc.NodeStatusChanges(ctx, node.ID)
	require.NoError(t, err)
	require.Len(t, trail, 2)
	assert.Equal(t, orchestration.NodeActive, trail[0].Status)
	assert.Equal(t, orchestration.ActorBot, trail[0].Actor.Kind)
	assert.Equal(t, orchestration.DefaultBotID, trail[0].Actor.ID)
	assert.Contains(t, trail[0].Actor.Name, chat.ID)
	assert.Equal(t, "the owner asked for more workers", trail[0].Reason)

	require.NoError(t, w.svc.DrainNode(ctx, node.ID, orchestration.ByServer("")))

	used, err := pi.ResumeNodeWithResponse(ctx, node.ID, why)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, used.StatusCode(), "an approval for once is used")

	user, err := w.svc.Users().AddUser(ctx, userName, userPassword)
	require.NoError(t, err)

	b := w.browser()
	require.Equal(t, http.StatusNoContent, b.signIn(userName, userPassword).status)

	byHand := b.do(http.MethodPost, "/nodes/"+node.ID+"/resume", `{"reason":"checked by hand"}`)
	require.Equal(t, http.StatusOK, byHand.status, string(byHand.body))

	trail, err = w.svc.NodeStatusChanges(ctx, node.ID)
	require.NoError(t, err)
	assert.Equal(t, orchestration.NodeActor{Kind: orchestration.ActorUser, ID: user.ID, Name: userName},
		trail[0].Actor)
	assert.Equal(t, "checked by hand", trail[0].Reason)
}
