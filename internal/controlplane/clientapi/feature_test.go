package clientapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
)

// A feature's operation goes through the core's permission step: refused without a policy and without permission,
// and no feature loosens an operation of the core.
func TestAFeaturesOperationsAreAuthorized(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.srv.WithFeature(Feature{Policies: map[string]Policy{"Ours": OwnerOnly(), "Empty": {}, "ListSecrets": {}}})

	secrets := map[string]string{}

	for name, kind := range map[string]bearertoken.Kind{
		"owner": bearertoken.Owner, "coordinator": bearertoken.Coordinator,
	} {
		_, secret, err := w.svc.AddToken(t.Context(), name, kind)
		require.NoError(t, err)

		secrets[name] = secret
	}

	call := func(operationID, caller string) (bool, error) {
		reached := false
		handler := w.srv.authorize(func(context.Context, http.ResponseWriter, *http.Request, any) (any, error) {
			reached = true

			return "answered", nil
		}, operationID)

		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.Header.Set("Authorization", "Bearer "+secrets[caller])

		_, err := handler(r.Context(), httptest.NewRecorder(), r, nil)

		return reached, err
	}

	for _, c := range []struct {
		operation, caller string
		reached           bool
		err               string
	}{
		{"Ours", "owner", true, ""},
		{"Ours", "coordinator", false, "forbidden: only the owner's token may do this"},
		{"Unlisted", "owner", false, "operation Unlisted has no policy"},
		{"Empty", "owner", false, "operation Empty has no policy"},
		{"Empty", "coordinator", false, "operation Empty has no policy"},
		{"ListSecrets", "owner", true, ""},
		{"ListSecrets", "coordinator", false, "forbidden: only the owner's token may do this"},
	} {
		reached, err := call(c.operation, c.caller)
		assert.Equal(t, c.reached, reached, "%s by the %s", c.operation, c.caller)

		if c.err == "" {
			require.NoError(t, err)
		} else {
			require.EqualError(t, err, c.err)
		}
	}
}
