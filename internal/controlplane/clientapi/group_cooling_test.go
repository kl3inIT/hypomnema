package clientapi

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

func TestAccountJSONIncludesAntigravityGroups(t *testing.T) {
	t.Parallel()

	until := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	a := subscription.Account{Account: orchestration.Account{
		Runtime: "antigravity",
		GroupCooling: map[agyquota.Group]orchestration.GroupRest{
			agyquota.Gemini:     {Until: until, Code: "usage_limit", Reason: "quota exhausted"},
			agyquota.ThirdParty: {Until: until.Add(-time.Hour), Code: "rate_limit"},
		},
	}}
	body, err := json.Marshal(toAccount(a))
	require.NoError(t, err)
	var result map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &result))
	require.JSONEq(t, `"usage_limit"`, string(result["cooling_code"]))
	require.JSONEq(t, `[
		{"quota_group":"gemini","cooling_until":"2026-12-30T12:00:00Z",
		 "cooling_code":"usage_limit","cooling_reason":"quota exhausted"},
		{"quota_group":"3p","cooling_until":"2026-12-30T11:00:00Z","cooling_code":"rate_limit"}
	]`, string(result["group_cooling"]))
}
