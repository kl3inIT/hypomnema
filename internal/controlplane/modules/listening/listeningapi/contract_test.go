package listeningapi_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/api"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modules/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// What a caller of social listening's operations meets, over HTTP: it was written against the one generated server
// and holds for the feature's own (issue #3059).

// operation is one of the ten, with a request that passes the contract, the call it makes and its answer.
type operation struct {
	id, method, path, body string
	call                   string
	status                 int
	answer                 string
	// long: its answer may come after the server's write timeout.
	long bool
}

const sourcesAnswer = `{"counts":{"broken":1,"could_be_on":0,"unverified":0,"working":0},"sources":[{"adds":"Posts.",` +
	`"backends":[{"key":{"adds":"Its search.","get_url":"https://example.com/key","present":true,"secret":"x-key"},` +
	`"last_error":{"at":"2026-12-30T09:00:00Z","backend":"api","code":"refused","detail":"HTTP 403","fix":"Wait."},` +
	`"last_ok_at":"2026-12-30T09:00:00Z","name":"api","opt_in":true,"rest_code":"refused",` +
	`"resting_until":"2026-12-30T09:00:00Z","state":"resting"},{"name":"page","opt_in":false,"state":"ready"}],` +
	`"checked_at":"2026-12-30T09:00:00Z","code":"refused","group":"broken","label":"X",` +
	`"last_error":{"at":"2026-12-30T09:00:00Z","backend":"api","code":"refused","detail":"HTTP 403","fix":"Wait."},` +
	`"last_success_at":"2026-12-30T09:00:00Z","name":"x","on":true,"page":"muse","regressed":true,` +
	`"signed":{"account":{"cause":"","checked_at":"2026-12-30T09:00:00Z","label":"me",` +
	`"signed_in_at":"2026-12-30T09:00:00Z","state":"signed_in"},"consent":"Agree?",` +
	`"consented_at":"2026-12-30T09:00:00Z","sign_in_url":"https://example.com/in","stop_cause":"a rate-limit page",` +
	`"stopped_until":"2026-12-30T09:00:00Z"}}]}` + "\n"

func operations() []operation {
	const source = "/gateway/listening/sources/x"

	return []operation{
		{id: "GetListening", method: http.MethodGet, path: "/gateway/listening", call: "States"},
		{
			id: "SetListeningSource", method: http.MethodPut, path: source, body: `{"on":true}`,
			call: "SetSource x true",
		},
		{
			id: "SetListeningOrder", method: http.MethodPut, path: source + "/order",
			body: `{"backends":["page","api"]}`, call: "SetOrder x [page api]",
		},
		{id: "TestListeningSource", method: http.MethodPost, path: source + "/test", call: "Test x", long: true},
		{id: "ConsentListeningSource", method: http.MethodPost, path: source + "/consent", call: "Consent x"},
		{
			id: "StartListeningSignIn", method: http.MethodPost, path: source + "/sign-in", call: "SignInStart x",
			status: http.StatusNoContent,
		},
		{
			id: "CheckListeningSignIn", method: http.MethodPost, path: source + "/sign-in/check", body: `{"label":"me"}`,
			call: "SignInCheck x me", status: http.StatusOK, answer: `{"done":false,"waiting":"the code"}` + "\n", long: true,
		},
		{
			id: "PasteListeningCookies", method: http.MethodPut, path: source + "/account",
			body: `{"cookies":"a=b","label":"me"}`, call: "PasteCookies x a=b me", long: true,
		},
		{id: "SignOutListeningAccount", method: http.MethodDelete, path: source + "/account", call: "SignOut x"},
		{
			id: "SetListeningKey", method: http.MethodPut, path: source + "/backends/api/key", body: `{"key":"k"}`,
			call: "SetKey x api k",
		},
	}
}

// want is an operation's answer: the sources, unless it says another.
func (o operation) want() (int, string) {
	if o.status == 0 {
		return http.StatusOK, sourcesAnswer
	}

	return o.status, o.answer
}

// recorded keeps the calls that reached social listening, and answers each with err when it is set.
type recorded struct {
	mu    sync.Mutex
	calls []string
	err   error
	// takes is how long the first call of a request takes.
	takes time.Duration
}

func (r *recorded) call(format string, args ...any) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.calls) == 0 {
		time.Sleep(r.takes)
	}

	r.calls = append(r.calls, fmt.Sprintf(format, args...))

	return r.err
}

// took returns the calls since the last took.
func (r *recorded) took() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	calls := r.calls
	r.calls = nil

	return calls
}

func (r *recorded) States(context.Context) ([]listening.SourceState, error) {
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	failed := &listening.Failure{
		Code: listening.CodeRefused, Detail: "HTTP 403", Backend: "api", At: at, Fix: "Wait.",
	}

	return []listening.SourceState{{
		Name: "x", Label: "X", Adds: "Posts.", Page: "muse", On: true, Group: listening.GroupBroken, Regressed: true,
		CheckedAt: at, LastSuccess: at, LastError: failed, Code: listening.CodeRefused,
		Backends: []listening.BackendState{
			{
				Name: "api", OptIn: true, Resting: &listening.SourceError{Code: listening.CodeRefused, Until: at},
				LastOK: at, LastError: failed, Key: &listening.KeyState{
					APIKey: listening.APIKey{Secret: "x-key", Get: "https://example.com/key", Adds: "Its search."}, Present: true,
				},
			},
			{Name: "page"},
		},
		Signed: &listening.SignedState{
			Consent: "Agree?", ConsentedAt: at, StoppedUntil: at, StopCause: "a rate-limit page",
			SignInURL: "https://example.com/in",
			Account:   &listening.Account{Label: "me", State: "signed_in", SignedInAt: at, CheckedAt: at},
		},
	}}, r.call("States")
}

func (r *recorded) SetSource(_ context.Context, source string, on bool) error {
	return r.call("SetSource %s %t", source, on)
}

func (r *recorded) SetOrder(_ context.Context, source string, backends []string) error {
	return r.call("SetOrder %s %v", source, backends)
}

func (r *recorded) Test(_ context.Context, source string) error { return r.call("Test %s", source) }

func (r *recorded) Consent(_ context.Context, source string) error {
	return r.call("Consent %s", source)
}

func (r *recorded) SignInStart(_ context.Context, source string) error {
	return r.call("SignInStart %s", source)
}

func (r *recorded) SignInCheck(_ context.Context, source, label string) (listening.SignIn, error) {
	return listening.SignIn{Waiting: "the code"}, r.call("SignInCheck %s %s", source, label)
}

func (r *recorded) PasteCookies(_ context.Context, source, header, label string) error {
	return r.call("PasteCookies %s %s %s", source, header, label)
}

func (r *recorded) SignOut(_ context.Context, source string) error {
	return r.call("SignOut %s", source)
}

func (r *recorded) SetKey(_ context.Context, source, backend, key string) error {
	return r.call("SetKey %s %s %s", source, backend, key)
}

type answer struct {
	status int
	body   string
	header http.Header
}

// send makes one request on its own connection; err is a connection the server cut.
func (w *world) send(secret, method, path, body string) (answer, error) {
	w.t.Helper()

	r, err := http.NewRequestWithContext(w.t.Context(), method, w.url+path, strings.NewReader(body))
	require.NoError(w.t, err)

	r.Close = true
	// Named, so the client leaves the answer as it was sent.
	r.Header.Set("Accept-Encoding", "identity")

	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}

	if secret != "" {
		r.Header.Set("Authorization", "Bearer "+secret)
	}

	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return answer{}, err
	}

	defer func() { _ = resp.Body.Close() }()

	read, err := io.ReadAll(resp.Body)

	return answer{status: resp.StatusCode, body: string(read), header: resp.Header}, err
}

func (w *world) ask(secret, method, path, body string) answer {
	w.t.Helper()

	got, err := w.send(secret, method, path, body)
	require.NoError(w.t, err)

	return got
}

// refusal is an error's whole body.
func refusal(code, message string) string {
	return fmt.Sprintf(`{"code":%q,"message":%q}`+"\n", code, message)
}

// outside is the refusal of a body its schema does not take.
func outside(schema, reason string) string {
	return refusal("validation_failed",
		"request body has an error: doesn't match schema #/components/schemas/"+schema+": "+reason)
}

// The operations are the contract's under its address, so one added there without a row here fails.
func TestTheOperationsAreTheContracts(t *testing.T) {
	t.Parallel()

	spec, err := openapi3.NewLoader().LoadFromData(api.Spec)
	require.NoError(t, err)

	var want, got []string

	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			if strings.HasPrefix(path, "/gateway/listening") {
				want = append(want, op.OperationID+" "+method+" "+
					strings.NewReplacer("{source}", "x", "{backend}", "api").Replace(path))
			}
		}
	}

	for _, op := range operations() {
		got = append(got, op.id+" "+op.method+" "+op.path)
	}

	slices.Sort(want)
	slices.Sort(got)
	assert.Len(t, got, 10)
	assert.Equal(t, want, got)
}

// Each address answers the owner; a request with no token or an unknown one, a coordinator's and a Bot's are refused
// in the same words and reach nothing.
func TestOnlyTheOwnerCallsAnOperation(t *testing.T) {
	t.Parallel()

	l := &recorded{}
	w := newWorld(t, l)
	owner := w.secret("web", bearertoken.Owner)
	coordinator := w.secret("laptop", bearertoken.Coordinator)
	bot := w.botSecret()

	unknown, err := bearertoken.Generate(bearertoken.Owner)
	require.NoError(t, err)

	for _, op := range operations() {
		for name, secret := range map[string]string{"no token": "", "unknown token": unknown} {
			who := op.id + ", " + name
			got := w.ask(secret, op.method, op.path, op.body)
			assert.Equal(t, http.StatusUnauthorized, got.status, who)
			assert.Equal(t, refusal("unauthorized", "signing in or a valid bearer token is required"), got.body, who)
			assert.Equal(t, `Bearer realm="hypomnema"`, got.header.Get("WWW-Authenticate"), who)
		}

		for name, secret := range map[string]string{"coordinator": coordinator, "bot": bot} {
			who := op.id + ", " + name
			got := w.ask(secret, op.method, op.path, op.body)
			assert.Equal(t, http.StatusForbidden, got.status, who)
			assert.Equal(t, refusal("forbidden", "forbidden: only the owner's token may do this"), got.body, who)
		}

		assert.Empty(t, l.took(), op.id+": a refused request reaches nothing")

		status, body := op.want()
		got := w.ask(owner, op.method, op.path, op.body)
		assert.Equal(t, status, got.status, op.id)
		assert.Equal(t, body, got.body, op.id)

		if calls := l.took(); assert.NotEmpty(t, calls, op.id) {
			assert.Equal(t, op.call, calls[0], op.id)
		}
	}
}

// Only the operations that wait for a site may answer after the server's write timeout.
func TestOnlyALongOperationOutlivesTheWriteTimeout(t *testing.T) {
	t.Parallel()

	for _, op := range operations() {
		t.Run(op.id, func(t *testing.T) {
			t.Parallel()

			w := newWorldWithin(t, &recorded{takes: 600 * time.Millisecond}, 300*time.Millisecond)
			got, err := w.send(w.secret("web", bearertoken.Owner), op.method, op.path, op.body)

			if !op.long {
				require.Error(t, err, "%d %s", got.status, got.body)

				return
			}

			require.NoError(t, err)

			status, _ := op.want()
			assert.Equal(t, status, got.status)
		})
	}
}

// What social listening answers with an error, in the API's codes and words; an unknown one shows nothing of itself.
func TestAnOperationsErrors(t *testing.T) {
	t.Parallel()

	l := &recorded{}
	w := newWorld(t, l)
	none := newWorld(t, nil)
	owner, noneOwner := w.secret("web", bearertoken.Owner), none.secret("web", bearertoken.Owner)

	for _, op := range operations() {
		for _, c := range []struct {
			err    error
			status int
			body   string
		}{
			{
				fmt.Errorf("%w: agree first", listening.ErrInvalid), http.StatusBadRequest,
				refusal("invalid_request", "invalid request: invalid plan: agree first"),
			},
			{
				fmt.Errorf("%w: source x", listening.ErrNotFound), http.StatusNotFound,
				refusal("not_found", "not found: not found: source x"),
			},
			{
				fmt.Errorf("%w: the browser is off", orchestration.ErrUnavailable), http.StatusServiceUnavailable,
				refusal("unavailable", "unavailable: the browser is off"),
			},
			{errors.New("disk at /secret"), http.StatusInternalServerError, refusal("internal_error", "internal error")},
		} {
			if op.id == "GetListening" && (errors.Is(c.err, listening.ErrInvalid) || errors.Is(c.err, listening.ErrNotFound)) {
				continue // It names no source, so States returns neither.
			}

			l.err = c.err
			got := w.ask(owner, op.method, op.path, op.body)
			assert.Equal(t, c.status, got.status, "%s, %s", op.id, c.err)
			assert.Equal(t, c.body, got.body, op.id)
		}

		got := none.ask(noneOwner, op.method, op.path, op.body)
		assert.Equal(t, http.StatusServiceUnavailable, got.status, op.id)
		assert.Equal(t, refusal("unavailable", "unavailable: this control plane has no social listening"), got.body, op.id)
	}
}

// The contract's validator, the body limit and the other limits stand before the operations, in the same words.
func TestARequestOutsideTheContractIsRefused(t *testing.T) {
	t.Parallel()

	const source = "/gateway/listening/sources/x"

	l := &recorded{}
	w := newWorld(t, l)
	owner := w.secret("web", bearertoken.Owner)
	long := strings.Repeat("x", 65)
	field := func(name string, length int) string { return `{"` + name + `":"` + strings.Repeat("x", length) + `"}` }

	for _, c := range []struct {
		name, method, path, body string
		status                   int
		answer                   string
	}{
		{
			"a body over 1 MiB", http.MethodPut, source + "/account", field("cookies", 1<<20),
			http.StatusRequestEntityTooLarge, refusal("request_too_large", "reading failed: http: request body too large"),
		},
		{
			"a source's name over 64", http.MethodPost, "/gateway/listening/sources/" + long + "/test", "",
			http.StatusBadRequest,
			refusal("validation_failed",
				`parameter "source" in path has an error: maximum string length is 64`),
		},
		{
			"a backend's name over 64", http.MethodPut, source + "/backends/" + long + "/key", `{"key":"k"}`,
			http.StatusBadRequest,
			refusal("validation_failed",
				`parameter "backend" in path has an error: maximum string length is 64`),
		},
		{
			"no body", http.MethodPut, source, "",
			http.StatusBadRequest, refusal("validation_failed", "request body has an error: value is required but missing"),
		},
		{
			"no check body", http.MethodPost, source + "/sign-in/check", "",
			http.StatusBadRequest, refusal("validation_failed", "request body has an error: value is required but missing"),
		},
		{
			"a body that is not JSON", http.MethodPut, source, `{"on":`,
			http.StatusBadRequest,
			refusal("validation_failed",
				"request body has an error: failed to decode request body: unexpected EOF"),
		},
		{
			"a field of another type", http.MethodPut, source, `{"on":"yes"}`,
			http.StatusBadRequest, outside("ListeningSwitch", "on: value must be a boolean"),
		},
		{
			"an unknown field", http.MethodPut, source, `{"on":true,"off":true}`,
			http.StatusBadRequest, outside("ListeningSwitch", `property "off" is unsupported`),
		},
		{
			"no backends", http.MethodPut, source + "/order", `{"backends":[]}`,
			http.StatusBadRequest, outside("ListeningOrder", "backends: minimum number of items is 1"),
		},
		{
			"cookies over 16384", http.MethodPut, source + "/account", field("cookies", 16385),
			http.StatusBadRequest, outside("ListeningCookies", "cookies: maximum string length is 16384"),
		},
		{
			"a key over 1024", http.MethodPut, source + "/backends/api/key", field("key", 1025),
			http.StatusBadRequest, outside("ListeningNewKey", "key: maximum string length is 1024"),
		},
		{
			"a label over 80", http.MethodPost, source + "/sign-in/check", field("label", 81),
			http.StatusBadRequest, outside("ListeningSignInCheck", "label: maximum string length is 80"),
		},
		{
			"another method", http.MethodPatch, source, `{"on":true}`,
			http.StatusNotFound, refusal("not_found", "method not allowed"),
		},
		{
			"another address", http.MethodGet, "/gateway/listening/nothing", "",
			http.StatusNotFound, refusal("not_found", "no matching operation was found"),
		},
	} {
		got := w.ask(owner, c.method, c.path, c.body)
		assert.Equal(t, c.status, got.status, c.name)
		assert.Equal(t, c.answer, got.body, c.name)
	}

	assert.Empty(t, l.took(), "a refused request reaches nothing")
}

// The answers go gzipped to a client that accepts it, as the API's others.
func TestTheSourcesAreCompressed(t *testing.T) {
	t.Parallel()

	w := newWorld(t, &recorded{})

	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, w.url+"/gateway/listening", http.NoBody)
	require.NoError(t, err)
	r.Header.Set("Authorization", "Bearer "+w.secret("web", bearertoken.Owner))
	r.Header.Set("Accept-Encoding", "gzip")

	resp, err := http.DefaultClient.Do(r)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))
	assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
}
