package orchestration

import "github.com/kl3inIT/hypomnema/internal/shared/agenttool"

// The modules of this package's control plane are one that is no feature, so that no test here names one.
func init() {
	agenttool.UseModules(agenttool.ToolFamily{Name: "made_up", Pattern: "made_up_*", Tools: []string{"made_up_tool"},
		InOffer: true, WhenToUse: "Try the made-up module with made_up_tool."})
}
