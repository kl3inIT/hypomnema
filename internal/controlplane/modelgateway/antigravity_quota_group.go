package modelgateway

import "github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"

// agyQuotaGroup is an Antigravity shared quota bucket (From: Orca f696224dc28,
// src/main/antigravity/agy-quota-group.ts:13-28): Gemini/Gemma/tab models share
// one bucket, third-party (Claude/GPT/o1/o3/o4) models share another, and an
// unknown model cools or checks all groups.
type agyQuotaGroup = agyquota.Group

const (
	agyGroupGemini = agyquota.Gemini
	agyGroup3P     = agyquota.ThirdParty
	agyGroupAll    = agyquota.All
)

// antigravityQuotaGroup maps an Antigravity model id to its shared quota group;
// unknown or empty models map to agyGroupAll (From: Orca agy-quota-group.ts:16-28).
func antigravityQuotaGroup(model string) agyQuotaGroup {
	return agyquota.ForModel(model)
}

func agyCooldownKey(account string, group agyQuotaGroup) string {
	return account + "\x00" + string(group)
}
