package clientapi

import (
	"net/http"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Feature is a feature's part of the contract, served by its own generated server on the API's router (issue #3059),
// as octo-lib's modules add their routes to the host's (module/module.go:34-40).
type Feature struct {
	// Policies says who may call each of its operations, by operationId; one that is not in it, or has
	// the zero Policy, is refused.
	Policies map[string]Policy
	// Mount adds its routes to the router with what the core's own have.
	Mount func(Mount)
}

// Mount is what a feature's generated server is made with.
type Mount struct {
	Router  *http.ServeMux
	BaseURL string
	// Authorize signs the caller in and applies the operation's policy; every operation goes through it.
	Authorize openapi.StrictMiddlewareFunc
	// RequestError and AnswerError write the API's errors.
	RequestError func(http.ResponseWriter, *http.Request, error)
	AnswerError  func(http.ResponseWriter, *http.Request, error)
}

// OwnerOnly lets only the owner's tokens and sessions call an operation.
func OwnerOnly() Policy { return Policy{scope: scopeOwner} }

// OwnerOnlyLong is OwnerOnly for an operation that may outlive the server's write timeout.
func OwnerOnlyLong() Policy { return Policy{scope: scopeOwner, long: true} }

// WithFeature adds a feature's operations; Register serves them.
func (s *Server) WithFeature(f Feature) *Server {
	s.features = append(s.features, f)

	return s
}

// policyOf is an operation's policy: the core's, which no feature changes, else its feature's.
func (s *Server) policyOf(operationID string) (Policy, bool) {
	if p, ok := policies[operationID]; ok {
		return p, true
	}

	for _, f := range s.features {
		if p := f.Policies[operationID]; p != (Policy{}) {
			return p, true
		}
	}

	return Policy{}, false
}
