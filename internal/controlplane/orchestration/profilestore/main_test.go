package profilestore_test

import (
	"os"
	"testing"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// TestMain pins the tests to a fixed role routing, testdata/role_routing.yaml, so the shipped default
// (role_routing.yaml, the owner's live routing, issue #2440) can change without rewriting the scenarios.
func TestMain(m *testing.M) {
	raw, err := os.ReadFile("testdata/role_routing.yaml")
	if err != nil {
		panic(err)
	}

	profilestore.DefaultRoleRouting = string(raw)

	os.Exit(m.Run())
}
