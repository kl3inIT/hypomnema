package listeningapi_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/api"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modules/listening/listeningapi"
)

// Every operation tagged listening has a policy and is left out of the core's server, and no policy names another
// operation, as clientapi's TestEveryOperationHasAPolicy checks the core's.
func TestEveryOperationHasAPolicy(t *testing.T) {
	t.Parallel()

	spec, err := openapi3.NewLoader().LoadFromData(api.Spec)
	require.NoError(t, err)

	policies := listeningapi.Feature(nil).Policies
	ops := map[string]bool{}

	for _, item := range spec.Paths.Map() {
		for _, op := range item.Operations() {
			if slices.Contains(op.Tags, "listening") {
				ops[op.OperationID] = true
				assert.Contains(t, policies, op.OperationID)
				assert.Contains(t, op.Tags, "module", op.OperationID)
			}
		}
	}

	for id := range policies {
		assert.True(t, ops[id], "policy for unknown operation %s", id)
	}
}

// An operation whose policy is missing is refused, the owner too, and reaches nothing.
func TestAnOperationWithoutAPolicyIsRefused(t *testing.T) {
	t.Parallel()

	l := &recorded{}
	f := listeningapi.Feature(l)
	clear(f.Policies)

	w := newWorldOf(t, func(srv *clientapi.Server) { srv.WithFeature(f) }, 0)
	owner := w.secret("web", bearertoken.Owner)

	for _, op := range operations() {
		got := w.ask(owner, op.method, op.path, op.body)
		assert.Equal(t, http.StatusInternalServerError, got.status, op.id)
		assert.Equal(t, refusal("internal_error", "internal error"), got.body, op.id)
	}

	assert.Empty(t, l.took())
}
