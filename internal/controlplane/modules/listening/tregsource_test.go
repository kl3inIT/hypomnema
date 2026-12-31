package listening_test

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modules/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Issue #3058: X, TikTok, Threads, LinkedIn and Instagram read through treg's free calls, against a fake treg.to that
// answers the shapes of testdata/treg.json, taken from live answers with every value invented.

var tregNow = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

var tregSourceNames = []string{
	listening.SourceX, listening.SourceTikTok, listening.SourceThreads, listening.SourceLinkedIn,
	listening.SourceInstagram,
}

type tregReply struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

type tregAsked struct {
	method, id, query, body string
	at                      time.Time
}

type tregWorld struct {
	*listening.Service

	clock *clock
	vault *vaultFake

	mu sync.Mutex
	// shapes are the recorded answers; reply, when set, answers in their place.
	shapes  map[string]tregReply
	reply   func(source string) tregReply
	asked   []tregAsked
	running int
	most    int
	// waiting, when set, is called at each wait between two calls.
	waiting func()
}

func tregShapes(t *testing.T) map[string]tregReply {
	t.Helper()

	raw, err := os.ReadFile("testdata/treg.json")
	require.NoError(t, err)

	var out map[string]tregReply
	require.NoError(t, json.Unmarshal(raw, &out))

	return out
}

// newTreg is every source as the control plane registers it, without a Muse, over a fake treg.to. Any other request,
// as a signed-in backend's to its site, fails the test.
func newTreg(t *testing.T, key bool) *tregWorld {
	t.Helper()

	w := &tregWorld{clock: &clock{at: tregNow}, vault: newVault(), shapes: tregShapes(t)}
	if key {
		w.vault.secrets[treg.KeySecret] = fakeKey
	}

	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.serve(t, rw, r)
	}))
	t.Cleanup(srv.Close)

	never := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		t.Errorf("a site was asked: %s", r.URL)

		return nil, context.Canceled
	})}

	platforms := append(listening.MuseSources(nil, never), listening.SignedSources(listening.Endpoints{
		YtDlp: func(context.Context, ...string) ([]byte, string, error) {
			t.Error("yt-dlp was run")

			return nil, "", context.Canceled
		},
	}, never)...)

	w.Service = listening.New(listening.Config{
		Platforms: listening.WithTreg(platforms, treg.New(treg.Config{Secrets: w.vault, BaseURL: srv.URL})),
		Now:       w.clock.Now, DB: migrated(t), Secrets: w.vault,
		Sleep: func(ctx context.Context, d time.Duration) error {
			w.clock.Advance(d)

			w.mu.Lock()
			waiting := w.waiting
			w.mu.Unlock()

			if waiting != nil {
				waiting()
			}

			return ctx.Err()
		},
	})

	return w
}

func (w *tregWorld) serve(t *testing.T, rw http.ResponseWriter, r *http.Request) {
	t.Helper()

	id := strings.TrimPrefix(r.URL.Path, "/call/")
	assert.True(t, strings.HasSuffix(id, ":free"), "a request left without :free: %s", r.URL.Path)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("reading a request: %v", err)
	}

	source := ""
	for s, known := range listening.TregIDs() {
		if known == id {
			source = s
		}
	}

	w.mu.Lock()
	w.running++
	w.most = max(w.most, w.running)
	w.asked = append(w.asked, tregAsked{
		method: r.Method, id: id, query: r.URL.RawQuery, body: string(body), at: w.clock.Now(),
	})
	answer := w.shapes[source]

	if w.reply != nil {
		answer = w.reply(source)
	}
	w.mu.Unlock()

	// Long enough that two calls at once would be seen together.
	time.Sleep(time.Millisecond)

	w.mu.Lock()
	w.running--
	w.mu.Unlock()

	for k, v := range answer.Headers {
		rw.Header().Set(k, v)
	}

	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(max(answer.Status, http.StatusOK))
	_, _ = rw.Write(answer.Body)
}

func (w *tregWorld) calls() []tregAsked {
	w.mu.Lock()
	defer w.mu.Unlock()

	return slices.Clone(w.asked)
}

func (w *tregWorld) answers(reply func(source string) tregReply) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.reply = reply
}

func (w *tregWorld) turnOn(t *testing.T, sources ...string) {
	t.Helper()

	for _, s := range sources {
		require.NoError(t, w.SetSource(t.Context(), s, true), s)
	}
}

// tregPlan reads each source through treg alone, a year back.
func tregPlan(sources []string, queries ...string) listening.Plan {
	p := plan(sources, queries...)
	p.WindowDays, p.Backends = 365, map[string]string{}

	for _, s := range sources {
		p.Backends[s] = listening.BackendTreg
	}

	return p
}

func (w *tregWorld) search(t *testing.T, p listening.Plan) listening.Answer {
	t.Helper()

	a, err := w.Search(t.Context(), p, listening.Caller{})
	require.NoError(t, err)

	return a
}

func attemptOf(t *testing.T, a listening.Answer, source string) listening.Attempt {
	t.Helper()

	streams := coverageOf(t, a, source).Streams
	require.NotEmpty(t, streams)

	for _, at := range streams[len(streams)-1].Tried {
		if at.Backend == listening.BackendTreg {
			return at
		}
	}

	require.Failf(t, "treg was not tried", "%s: %+v", source, streams)

	return listening.Attempt{}
}

func tregJSON(status int, body string, headers ...string) tregReply {
	r := tregReply{Status: status, Headers: map[string]string{}, Body: json.RawMessage(body)}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Headers[headers[i]] = headers[i+1]
	}

	return r
}

// Do 1, 8: each source's rows become items with their address, author, date and counts, without a Muse or an account.
func TestTregReadsEachSource(t *testing.T) {
	t.Parallel()

	want := map[string]struct {
		asked      tregAsked
		id, url    string
		author     string
		at         string
		engagement map[string]float64
	}{
		listening.SourceX: {
			asked: tregAsked{method: "POST", id: "treg.x.search.posts:free",
				body: `{"q":"toll tags since:2025-12-30 until:2026-12-31"}`},
			id: "1900000000000000001", url: "https://x.com/example_user1/status/1900000000000000001",
			author: "example_user1", at: "2026-12-21T08:00:00Z",
			engagement: map[string]float64{"likes": 20, "reposts": 20, "replies": 20, "quotes": 20, "views": 20},
		},
		listening.SourceTikTok: {
			asked: tregAsked{method: "POST", id: "treg.tiktok.search.videos:free", body: `{"limit":10,"q":"toll tags"}`},
			id:    "1900000000000000001", url: "https://www.tiktok.com/@example_user1/video/1900000000000000001",
			author: "example_user1", at: "2026-12-21T08:00:00Z",
			engagement: map[string]float64{"views": 20, "likes": 20, "comments": 20, "shares": 20, "saves": 20},
		},
		listening.SourceLinkedIn: {
			asked: tregAsked{method: "POST", id: "treg.linkedin.search.posts:free",
				body: `{"date_posted":"last-year","q":"toll tags"}`},
			id:     "urn:li:activity:7400000000000000001",
			url:    "https://www.linkedin.com/posts/example-user-1_example-activity-7400000000000000001-abcd",
			author: "Example User 1", at: "2026-12-21T08:00:00Z",
			engagement: map[string]float64{"reactions": 20, "comments": 20},
		},
		listening.SourceInstagram: {
			asked: tregAsked{method: "POST", id: "treg.instagram.search.reels:free", body: `{"q":"toll tags"}`},
			id:    "EXAMPLE0001", url: "https://www.instagram.com/reel/EXAMPLE0001/", author: "example_user1",
			at:         time.Unix(1798003600, 0).UTC().Format(time.RFC3339),
			engagement: map[string]float64{"likes": 20, "comments": 20, "views": 20, "shares": 20},
		},
		listening.SourceThreads: {
			asked: tregAsked{method: "GET", id: "scrapecreators.v1-threads-search:free",
				query: "end_date=2026-12-30&query=toll+tags&start_date=2025-12-30"},
			id: "EXAMPLE0001", url: "https://www.threads.com/@example_user1/post/EXAMPLE0001", author: "example_user1",
			at:         time.Unix(1798003600, 0).UTC().Format(time.RFC3339),
			engagement: map[string]float64{"likes": 10, "replies": 1, "reposts": 2, "quotes": 4, "shares": 3},
		},
	}
	require.ElementsMatch(t, tregSourceNames, slices.Collect(maps.Keys(want)))

	for source, c := range want {
		t.Run(source, func(t *testing.T) {
			t.Parallel()

			w := newTreg(t, true)
			w.turnOn(t, source)

			a := w.search(t, tregPlan([]string{source}, "toll tags"))
			assert.Equal(t, listening.StateOK, coverageOf(t, a, source).State)
			require.Len(t, a.Items, 2)

			it := byNative(a.Items)[c.id]
			assert.Equal(t, c.url, it.URL)
			assert.Equal(t, c.author, it.Author)
			assert.Equal(t, "Another example, on bus lanes and night traffic", it.Text)
			assert.Equal(t, c.engagement, it.Engagement)
			assert.Equal(t, listening.BackendTreg, it.Backend)
			assert.Equal(t, listening.EvidenceDirectPost, it.Evidence)
			require.NotNil(t, it.PublishedAt)
			assert.Equal(t, c.at, it.PublishedAt.Format(time.RFC3339))

			calls := w.calls()
			require.Len(t, calls, 1)
			calls[0].at = time.Time{}
			assert.Equal(t, c.asked, calls[0])
		})
	}
}

// Do 3: the same search served by another of treg's providers, whose rows name their fields otherwise, reads the same.
func TestTregReadsItsOtherProvidersRows(t *testing.T) {
	t.Parallel()

	for shape, id := range map[string]string{
		"x anyapi": "1900000000000000001", "tiktok anyapi": "1900000000000000001",
		"tiktok aweme": "1900000000000000001", "instagram scrapecreators": "EXAMPLE0001",
	} {
		t.Run(shape, func(t *testing.T) {
			t.Parallel()

			source, _, _ := strings.Cut(shape, " ")
			w := newTreg(t, true)
			w.turnOn(t, source)
			w.answers(func(string) tregReply { return w.shapes[shape] })

			a := w.search(t, tregPlan([]string{source}, "toll tags"))
			require.Len(t, a.Items, 2, "%+v", a.Coverage)

			it := byNative(a.Items)[id]
			assert.Equal(t, "example_user1", it.Author)
			assert.Equal(t, "Another example, on bus lanes and night traffic", it.Text)
			assert.NotContains(t, it.URL, "/i/", "a post's own address, not a redirect")
			assert.InDelta(t, 20, it.Engagement["likes"], 0)
			assert.InDelta(t, 20, it.Engagement["views"], 0)
			assert.Equal(t, 2026, it.PublishedAt.Year())
		})
	}
}

// Do 3: rows without the text, address or date a post needs are counted: all of them so is a failure, never zero
// posts; some of them, a read in part.
func TestTregRowsOfAnUnknownShapeAreAFailure(t *testing.T) {
	t.Parallel()

	known := `{"id":"1900000000000000000","author":"example_user0","text":"Example","created":"2026-12-20T08:00:00Z"}`

	for name, tc := range map[string]struct {
		rows   string
		state  string
		detail string
	}{
		"no known text":    {`{"id":"1","author":"a","words":"Example","created":"2026-12-20T08:00:00Z"}`, listening.StateNotRead, "1 of 1 rows"},
		"no address":       {`{"text":"Example","created":"2026-12-20T08:00:00Z"}`, listening.StateNotRead, "1 of 1 rows"},
		"another site":     {`{"url":"https://evil.example/1","text":"Example","created":"2026-12-20T08:00:00Z"}`, listening.StateNotRead, "1 of 1 rows"},
		"not even objects": {`"a","b"`, listening.StateNotRead, "2 of 2 rows"},
		"one of two":       {known + `,{"unknown":true}`, listening.StatePartial, "1 of 2 rows"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newTreg(t, true)
			w.turnOn(t, listening.SourceX)
			w.answers(func(string) tregReply {
				return tregJSON(200, `{"output":{"posts":[`+tc.rows+`]},"_treg":{"served_by":"new.x","outcome":"hit"}}`)
			})

			a := w.search(t, tregPlan([]string{listening.SourceX}, "toll tags"))
			cov := coverageOf(t, a, listening.SourceX)
			assert.Equal(t, tc.state, cov.State)
			assert.Equal(t, listening.CodeBroken, cov.Code)
			assert.Contains(t, attemptOf(t, a, listening.SourceX).Detail, tc.detail)
		})
	}

	t.Run("a Threads post without a date", func(t *testing.T) {
		t.Parallel()

		w := newTreg(t, true)
		w.turnOn(t, listening.SourceThreads)
		w.answers(func(string) tregReply {
			return tregJSON(200, `{"success":true,"posts":[{"url":"https://www.threads.com/@a/post/EXAMPLE0000",`+
				`"caption":{"text":"Example"}}]}`)
		})

		a := w.search(t, tregPlan([]string{listening.SourceThreads}, "toll tags"))
		assert.Equal(t, listening.CodeBroken, coverageOf(t, a, listening.SourceThreads).Code)
	})
}

// Do 2: a used-up allowance, a rate limit, a refusal and a route that stopped part way each keep their own code, and
// only a search every provider answered with no rows is no_results.
func TestTregFailuresKeepTheirCodes(t *testing.T) {
	t.Parallel()

	refused := func(scope string) string {
		return `{"detail":{"error":"sponsored_refused","message":"Make a paid call.","limit_scope":"` + scope + `"}}`
	}
	miss := func(more string) string {
		return `{"output":{"posts":[]},"raw":null,"_treg":{"served_by":null,"outcome":"miss"` + more + `}}`
	}
	asked := `,"tried":[{"provider":"a","outcome":"miss"},{"provider":"b","outcome":"miss"}]`
	code := []string{"X-Treg-Error-Code", "sponsored_refused"}

	for name, tc := range map[string]struct {
		reply tregReply
		code  listening.Code
		until time.Duration
	}{
		"used up for the tool": {tregJSON(429, refused("endpoint"), append(code, "Retry-After", "3600")...), listening.CodeLimitReached, time.Hour},
		"used up for the team": {tregJSON(429, refused("team"), code...), listening.CodeLimitReached, 12 * time.Hour},
		"two at once":          {tregJSON(429, refused("concurrency"), append(code, "Retry-After", "5")...), listening.CodeRateLimited, 5 * time.Second},
		"a provider's 429":     {tregJSON(429, `{"error":"slow down"}`, "Retry-After", "60"), listening.CodeRateLimited, time.Minute},
		"the key refused":      {tregJSON(401, `{"detail":"bad key"}`), listening.CodeRefused, 6 * time.Hour},
		"no free calls": {
			tregJSON(400, `{"detail":{"error":"sponsored_not_offered","message":"Make a paid call."}}`),
			listening.CodeRefused, 6 * time.Hour,
		},
		"dearer than a free call": {tregJSON(400, `{"detail":{"error":"sponsored_over_cap"}}`), listening.CodeLimitReached, 0},
		"every provider failed":   {tregJSON(502, `{"detail":{"error":"route_failed"}}`), listening.CodeBroken, 2 * time.Minute},
		"too slow":                {tregJSON(504, `{"detail":{"error":"sponsored_timeout"}}`), listening.CodeTimeout, time.Minute},
		"an endpoint gone":        {tregJSON(404, `{"detail":"unknown endpoint"}`), listening.CodeBroken, 2 * time.Minute},
		"stopped at the limit": {
			tregJSON(200, miss(`,"limit_scope":"team","retry_after_s":600`+asked), "X-Treg-Route-Stopped", "free_call_limit"),
			listening.CodeLimitReached, 10 * time.Minute,
		},
		"stopped at a dearer provider": {
			tregJSON(200, miss(`,"stopped_before":{"provider":"c"}`+asked), "X-Treg-Route-Stopped", "free_call_max"),
			listening.CodeLimitReached, 0,
		},
		"a provider failed on the way": {
			tregJSON(200, miss(`,"incomplete":true,"tried":[{"provider":"a","outcome":"error"},`+
				`{"provider":"b","outcome":"miss"}]`)),
			listening.CodeBroken, 2 * time.Minute,
		},
		"a provider skipped": {
			tregJSON(200, miss(`,"tried":[{"provider":"a","outcome":"miss"},{"provider":"b","outcome":"skipped"}]`)),
			listening.CodeBroken, 2 * time.Minute,
		},
		"no rows and nobody named": {tregJSON(200, miss("")), listening.CodeBroken, 2 * time.Minute},
		"no list of rows":          {tregJSON(200, `{"output":{}}`), listening.CodeBroken, 2 * time.Minute},
		"not JSON":                 {tregJSON(200, `<html>`), listening.CodeBroken, 2 * time.Minute},
		"every provider found nothing": {
			tregJSON(200, miss(asked), "X-Treg-Route-Outcome", "miss"), listening.CodeNoResults, 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newTreg(t, true)
			w.turnOn(t, listening.SourceX)
			w.answers(func(string) tregReply { return tc.reply })

			a := w.search(t, tregPlan([]string{listening.SourceX}, "toll tags"))
			at := attemptOf(t, a, listening.SourceX)
			assert.Equal(t, string(tc.code), at.Result, at.Detail)

			until := ""
			if tc.until > 0 {
				until = tregNow.Add(tc.until).Format(time.RFC3339)
			}

			assert.Equal(t, until, at.Until)
			assert.NotContains(t, at.Detail, "paid call", "treg's offer of a paid call never reaches the model")

			cov := coverageOf(t, a, listening.SourceX)
			assert.NotContains(t, cov.Fix, "sign in", "treg's failure is not the account's")
			assert.NotContains(t, cov.Fix, "account")

			if tc.code != listening.CodeNoResults {
				assert.Contains(t, cov.Fix, "treg")

				assert.Contains(t, stateOf(t, w.Service, listening.SourceX).LastError.Fix, "treg")
			}
		})
	}

	t.Run("a Threads search that found nothing", func(t *testing.T) {
		t.Parallel()

		w := newTreg(t, true)
		w.turnOn(t, listening.SourceThreads)
		w.answers(func(string) tregReply { return tregJSON(200, `{"success":true,"posts":[]}`) })
		a := w.search(t, tregPlan([]string{listening.SourceThreads}, "toll tags"))
		assert.Equal(t, listening.StateNoResults, coverageOf(t, a, listening.SourceThreads).State)
	})

	post := `{"url":"https://www.threads.com/@a/post/EXAMPLE0000","taken_at":1798000000,"caption":{"text":"Example"}}`

	for name, body := range map[string]string{
		"says it failed":                 `{"success":false,"posts":[]}`,
		"says it failed beside posts":    `{"success":false,"posts":[` + post + `]}`,
		"has no list of posts":           `{"success":true}`,
		"has null for its list of posts": `{"success":true,"posts":null}`,
	} {
		t.Run("a Threads answer that "+name, func(t *testing.T) {
			t.Parallel()

			w := newTreg(t, true)
			w.turnOn(t, listening.SourceThreads)
			w.answers(func(string) tregReply { return tregJSON(200, body) })
			a := w.search(t, tregPlan([]string{listening.SourceThreads}, "toll tags"))
			assert.Equal(t, listening.CodeBroken, coverageOf(t, a, listening.SourceThreads).Code)
			assert.Empty(t, a.Items)
		})
	}
}

// Do 2: every id the backend holds is a free one, and an id without the suffix is not sent.
func TestTregIsOnlyEverAskedForFree(t *testing.T) {
	t.Parallel()

	ids := listening.TregIDs()
	assert.ElementsMatch(t, tregSourceNames, slices.Collect(maps.Keys(ids)))

	for source, id := range ids {
		assert.True(t, strings.HasSuffix(id, ":free"), "%s: %s", source, id)

		c := &tregCounter{}
		require.ErrorContains(t, listening.TregCallOf(t.Context(), c, strings.TrimSuffix(id, ":free")), ":free")
		assert.Zero(t, c.calls, "a paid id never reaches the client")
	}
}

type tregCounter struct{ calls int }

func (c *tregCounter) Call(context.Context, treg.CallRequest) (treg.Answer, error) {
	c.calls++

	return treg.Answer{}, nil
}

// Do 4: X, LinkedIn and TikTok are switched on with treg alone; nothing off comes on by itself.
func TestTregSwitchesASignedSourceOnWithoutItsAccount(t *testing.T) {
	t.Parallel()

	for _, source := range []string{listening.SourceX, listening.SourceLinkedIn, listening.SourceTikTok} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			w := newTreg(t, false)
			on := func() bool { return stateOf(t, w.Service, source).On }

			require.ErrorIs(t, w.SetSource(ctx, source, true), listening.ErrInvalid, "neither a key nor a consent")

			// A key alone, an order, a reading or an error turns nothing on.
			require.NoError(t, w.SetKey(ctx, listening.SourceThreads, listening.BackendTreg, fakeKey))
			assert.False(t, on(), "the key alone")

			var order []string
			for _, b := range stateOf(t, w.Service, source).Backends {
				order = append(order, b.Name)
			}

			require.Equal(t, listening.BackendTreg, order[0], "treg is asked first")
			slices.Reverse(order)
			require.NoError(t, w.SetOrder(ctx, source, order))
			assert.False(t, on(), "an order")

			listening.RecordReading(ctx, w.Service, source, true)
			assert.False(t, on(), "a reading")
			listening.RecordReading(ctx, w.Service, source, false)
			assert.False(t, on(), "an error")

			_, err := w.Search(ctx, plan([]string{source}, "toll tags"), listening.Caller{})
			require.ErrorIs(t, err, listening.ErrInvalid)

			// Switched on with treg: read, the account's backend neither asked nor blamed, though it is first.
			w.turnOn(t, source)
			assert.True(t, on())

			p := plan([]string{source}, "toll tags")
			p.WindowDays = 365
			a := w.search(t, p)
			assert.Equal(t, listening.StateOK, coverageOf(t, a, source).State, "%+v", a.Coverage)

			account := stateOf(t, w.Service, source)
			assert.Zero(t, account.Signed.ConsentedAt, "no consent was given")
			require.ErrorIs(t, w.SignInStart(ctx, source), listening.ErrInvalid, "nor may the account sign in")

			for _, at := range coverageOf(t, a, source).Streams[0].Tried {
				assert.NotEqual(t, listening.SignedBackend(source), at.Backend, "%+v", at)
			}

			p.Backends = map[string]string{source: listening.SignedBackend(source)}
			a = w.search(t, p)
			assert.True(t, coverageOf(t, a, source).Streams[0].Tried[0].Skipped, "nor when a plan pins it")

			// Switched off: nothing is asked, and it stays off.
			require.NoError(t, w.SetSource(ctx, source, false))
			assert.False(t, on())

			before := len(w.calls())
			_, err = w.Search(ctx, plan([]string{source}, "toll tags"), listening.Caller{})
			require.ErrorIs(t, err, listening.ErrInvalid)
			require.ErrorIs(t, w.Test(ctx, source, nil, true), listening.ErrInvalid)
			w.TestStale(ctx, nil)
			assert.False(t, on())

			for _, c := range w.calls()[before:] {
				assert.NotEqual(t, listening.TregIDs()[source], c.id)
			}
		})
	}
}

// Do 4: the consent card still opens the account's backend, and only it.
func TestConsentStillOpensTheAccount(t *testing.T) {
	t.Parallel()

	w := newTreg(t, true)
	w.turnOn(t, listening.SourceX)
	require.NoError(t, w.Consent(t.Context(), listening.SourceX))

	w.answers(func(string) tregReply { return tregJSON(502, `{}`) })
	a := w.search(t, plan([]string{listening.SourceX}, "toll tags"))
	tried := coverageOf(t, a, listening.SourceX).Streams[0].Tried
	require.GreaterOrEqual(t, len(tried), 2)
	assert.Equal(t, listening.BackendXGraphQL, tried[1].Backend, "with consent, the account's backend is in the chain")
	assert.Equal(t, string(listening.CodeNeedLogin), tried[1].Result)
}

// Do 4: a source switched off while its search waits for treg's turn sends nothing more.
func TestASourceSwitchedOffWhileTregWaitsIsNotAsked(t *testing.T) {
	t.Parallel()

	w := newTreg(t, true)
	w.turnOn(t, listening.SourceX)

	var once sync.Once

	w.waiting = func() {
		once.Do(func() { assert.NoError(t, w.SetSource(context.WithoutCancel(t.Context()), listening.SourceX, false)) })
	}

	a := w.search(t, tregPlan([]string{listening.SourceX}, "toll tags", "toll roads"))
	assert.Equal(t, listening.StateOff, coverageOf(t, a, listening.SourceX).State)
	assert.Len(t, w.calls(), 1, "the second search was waiting when the owner switched the source off")
}

// Do 5: one key serves the five sources: kept once it is there for all, and a new one ends the rest of all.
func TestOneTregKeyServesFiveSources(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newTreg(t, false)
	key := func(source string) listening.BackendState { return stateOf(t, w.Service, source).Backends[0] }

	for _, s := range tregSourceNames {
		require.Equal(t, listening.BackendTreg, key(s).Name)
		require.NotNil(t, key(s).Key)
		assert.False(t, key(s).Key.Present, s)
		assert.Contains(t, key(s).Key.Adds, "treg.to and its providers", "where the search words go")
	}

	require.NoError(t, w.SetKey(ctx, listening.SourceInstagram, listening.BackendTreg, fakeKey))
	w.turnOn(t, tregSourceNames...)

	w.answers(func(string) tregReply { return tregJSON(401, `{}`) })
	_ = w.search(t, tregPlan(tregSourceNames, "toll tags"))

	for _, s := range tregSourceNames {
		assert.True(t, key(s).Key.Present, s)
		assert.NotNil(t, key(s).Resting, "%s rests after the key was refused", s)
	}

	require.NoError(t, w.SetKey(ctx, listening.SourceX, listening.BackendTreg, "another-test-key"))

	for _, s := range tregSourceNames {
		assert.Nil(t, key(s).Resting, "%s asks again with the new key", s)
	}

	// The team's allowance used up is known to all five after one refusal, and a new key ends that too.
	w.answers(func(string) tregReply {
		return tregJSON(429, `{"detail":{"error":"sponsored_refused","limit_scope":"team"}}`,
			"X-Treg-Error-Code", "sponsored_refused")
	})

	before := len(w.calls())
	a := w.search(t, tregPlan(tregSourceNames, "toll tags"))
	assert.Len(t, w.calls(), before+1, "one refusal is enough")

	for _, s := range tregSourceNames {
		assert.Equal(t, listening.CodeLimitReached, coverageOf(t, a, s).Code, s)
	}

	w.answers(nil)
	require.NoError(t, w.SetKey(ctx, listening.SourceThreads, listening.BackendTreg, fakeKey))
	a = w.search(t, tregPlan(tregSourceNames, "toll tags"))

	for _, s := range tregSourceNames {
		assert.Equal(t, listening.StateOK, coverageOf(t, a, s).State, s)
	}
}

// Do 6: X alone is told the plan's topic as a phrase and its language; a value that is no language code is refused.
func TestOnlyXIsAskedInItsOwnOperators(t *testing.T) {
	t.Parallel()

	ask := func(t *testing.T, topic, language, query string) map[string]string {
		t.Helper()

		w := newTreg(t, true)
		w.turnOn(t, tregSourceNames...)

		p := tregPlan(tregSourceNames, query)
		p.Topic, p.Language = topic, language
		_ = w.search(t, p)

		out := map[string]string{}

		for _, c := range w.calls() {
			for s, id := range listening.TregIDs() {
				if id == c.id {
					out[s] = c.body + c.query
				}
			}
		}

		return out
	}

	const window = ` since:2025-12-30 until:2026-12-31`

	for name, tc := range map[string]struct{ topic, language, query, want string }{
		"the topic is the search": {"thu phí không dừng", "vi", "thu phí không dừng", `"thu phí không dừng" lang:vi`},
		"the topic in a search":   {"Thu phí không dừng", "vi", "lỗi thu phí không dừng", `lỗi "thu phí không dừng" lang:vi`},
		"one word":                {"VETC", "vi", "VETC lỗi", `VETC lỗi lang:vi`},
		"no language":             {"toll tags", "", "toll tags", `"toll tags"`},
		"already a phrase":        {"toll tags", "", `"toll tags" broken`, `"toll tags" broken`},
		"inside a word":           {"toll tag", "", "toll tags", `toll tags`},
		"no topic":                {"", "en", "toll tags broken", `toll tags broken lang:en`},
		"its own language":        {"", "vi", "VETC lang:en", `VETC lang:en`},
		"X's code for Indonesian": {"", "id", "jakarta", `jakarta lang:in`},
		"X's code for Hebrew":     {"", "he", "VETC", `VETC lang:iw`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := ask(t, tc.topic, tc.language, tc.query)

			var body struct{ Q string }
			require.NoError(t, json.Unmarshal([]byte(got[listening.SourceX]), &body))
			assert.Equal(t, tc.want+window, body.Q)

			for _, s := range []string{listening.SourceTikTok, listening.SourceLinkedIn, listening.SourceInstagram} {
				require.NoError(t, json.Unmarshal([]byte(got[s]), &body))
				assert.Equal(t, tc.query, body.Q, s)
			}

			assert.NotContains(t, got[listening.SourceThreads], "since")
		})
	}

	w := newTreg(t, true)
	w.turnOn(t, listening.SourceX)

	for _, bad := range []string{"vietnamese", "vi-VN", "v", "zz", "vi OR from:someone", "12"} {
		p := tregPlan([]string{listening.SourceX}, "toll tags")
		p.Language = bad
		_, err := w.Search(t.Context(), p, listening.Caller{})
		require.ErrorIs(t, err, listening.ErrInvalid, bad)
		assert.Contains(t, err.Error(), "language")
	}

	assert.Empty(t, w.calls())
}

// Do 7: free calls go one at a time over every source and search, far enough apart, and one search stops at its share.
func TestTregCallsAreSpacedAndASearchHasACap(t *testing.T) {
	t.Parallel()

	w := newTreg(t, true)
	w.turnOn(t, tregSourceNames...)

	var wg sync.WaitGroup

	answers := make([]listening.Answer, 2)
	for i := range answers {
		wg.Go(func() {
			a, err := w.Search(t.Context(), tregPlan(tregSourceNames, "a", "b", "c", "d", "e"), listening.Caller{})
			assert.NoError(t, err)

			answers[i] = a
		})
	}

	wg.Wait()

	calls := w.calls()
	require.Len(t, calls, 2*listening.MaxTregCalls)
	assert.Equal(t, 1, w.most, "one at a time")

	for i := 1; i < len(calls); i++ {
		assert.GreaterOrEqual(t, calls[i].at.Sub(calls[i-1].at), 7*time.Second)
	}

	for _, a := range answers {
		for _, s := range tregSourceNames {
			cov := coverageOf(t, a, s)
			assert.Equal(t, listening.StatePartial, cov.State, "%s was read, then left out at the cap", s)
			assert.Equal(t, listening.CodeRateLimited, cov.Code, s)
			assert.Contains(t, attemptOf(t, a, s).Detail, strconv.Itoa(listening.MaxTregCalls))
		}
	}

	assert.LessOrEqual(t, listening.MaxTregCalls*4, listening.TregHourCalls)
}

// Do 7: a call that would pass 50 in the last hour, or 200 today (UTC), is not made: the source says so, and until when.
// The live test of a source counts too.
func TestTregStopsAtTheHourAndTheDay(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newTreg(t, true)
	w.clock.at = time.Date(2026, 12, 30, 0, 30, 0, 0, time.UTC)
	w.turnOn(t, listening.SourceX)

	call := func() listening.Attempt {
		return attemptOf(t, w.search(t, tregPlan([]string{listening.SourceX}, "toll tags")), listening.SourceX)
	}

	require.NoError(t, w.Test(ctx, listening.SourceX, nil, true))
	require.GreaterOrEqual(t, len(w.calls()), 1, "the live test asks treg")
	first := w.calls()[0].at

	for len(w.calls()) < listening.TregHourCalls {
		require.Equal(t, "ok", call().Result)
	}

	at := call()
	assert.Equal(t, string(listening.CodeRateLimited), at.Result)
	assert.True(t, at.Skipped)
	assert.Contains(t, at.Detail, "50")
	assert.Equal(t, first.Add(time.Hour).Format(time.RFC3339), at.Until, "when the oldest call leaves the hour")
	assert.Len(t, w.calls(), listening.TregHourCalls)

	// It lifts by itself, with no rest left behind.
	w.clock.at = first.Add(time.Hour)
	require.Equal(t, "ok", call().Result)

	for len(w.calls()) < listening.TregDayCalls {
		if call().Result != "ok" {
			w.clock.Advance(10 * time.Minute)
		}
	}

	w.clock.Advance(2 * time.Hour)

	at = call()
	assert.Equal(t, string(listening.CodeLimitReached), at.Result)
	assert.Contains(t, at.Detail, "200")
	assert.Equal(t, "2026-12-31T00:00:00Z", at.Until)

	w.clock.at = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, "ok", call().Result, "a new day")
}

// Review of PR #3074: treg's failure stays the source's state when the backends asked after it find nothing, on the
// search that met it and on the next, which skips treg.
func TestTregsFailureOutlivesAnEmptyFallback(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		reply tregReply
		code  listening.Code
		until time.Duration
	}{
		"used up": {
			tregJSON(429, `{"detail":{"error":"sponsored_refused","limit_scope":"team"}}`,
				"X-Treg-Error-Code", "sponsored_refused", "Retry-After", "3600"),
			listening.CodeLimitReached, time.Hour,
		},
		"a rate limit":    {tregJSON(429, `{"error":"slow down"}`, "Retry-After", "60"), listening.CodeRateLimited, time.Minute},
		"the key refused": {tregJSON(401, `{"detail":"bad key"}`), listening.CodeRefused, 6 * time.Hour},
		"a route stopped part way": {
			tregJSON(200, `{"output":{"posts":[]},"_treg":{"outcome":"miss","limit_scope":"team","retry_after_s":600}}`,
				"X-Treg-Route-Stopped", "free_call_limit"),
			listening.CodeLimitReached, 10 * time.Minute,
		},
		"an unknown shape": {tregJSON(200, `{"output":{}}`), listening.CodeBroken, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newTreg(t, true)
			w.turnOn(t, listening.SourceX)
			w.answers(func(string) tregReply { return tc.reply })

			for _, search := range []string{"the search that met it", "the next, treg resting"} {
				a, err := w.Search(t.Context(), plan([]string{listening.SourceX}, "toll tags"), listening.Caller{
					Web: func(context.Context, string, int) (websearch.Answer, error) {
						return websearch.Answer{}, websearch.ErrNoResults
					},
				})
				require.NoError(t, err)

				cov := coverageOf(t, a, listening.SourceX)
				tried := cov.Streams[0].Tried
				require.Equal(t, string(listening.CodeNoResults), tried[len(tried)-1].Result, "%s: %+v", search, tried)
				assert.Equal(t, listening.StateNotRead, cov.State, search)
				assert.Equal(t, tc.code, cov.Code, search)
				assert.Contains(t, cov.Fix, "treg", search)

				if tc.until > 0 {
					assert.Contains(t, cov.Fix, tregNow.Add(tc.until).Format("15:04 UTC, Jan 2"), "%s: when it lifts", search)
				}
			}

			st := stateOf(t, w.Service, listening.SourceX)
			assert.Equal(t, listening.GroupBroken, st.Group)
			assert.Equal(t, tc.code, st.Code)
		})
	}
}

// Review of PR #3074: X's posts from the web search are of any language, and the coverage says so.
func TestAWebFallbackSaysTheLanguageWasNotApplied(t *testing.T) {
	t.Parallel()

	for language, want := range map[string]bool{"vi": true, "": false} {
		w := newTreg(t, true)
		w.turnOn(t, listening.SourceX)
		w.answers(func(string) tregReply { return tregJSON(502, `{}`) })

		p := plan([]string{listening.SourceX}, "toll tags")
		p.Language = language

		a, err := w.Search(t.Context(), p, listening.Caller{
			Web: func(context.Context, string, int) (websearch.Answer, error) {
				return websearch.Answer{Provider: "fake", Results: []websearch.Result{{
					URL: "https://x.com/someone/status/" + snowflake(tregNow.Add(-48*time.Hour)), Title: "a post",
					Snippet: "Toll tags fail again",
				}}}, nil
			},
		})
		require.NoError(t, err)
		require.Len(t, a.Items, 1)

		tried := coverageOf(t, a, listening.SourceX).Streams[0].Tried
		assert.Equal(t, want, strings.Contains(tried[len(tried)-1].Detail, "any language"), "%q: %+v", language, tried)
	}
}

// Review of PR #3074: while a limit of treg's holds for the whole team, Settings shows each source's treg resting until
// it lifts, not only the one that met it.
func TestSettingsShowsTheTeamsLimitOnEverySource(t *testing.T) {
	t.Parallel()

	w := newTreg(t, true)
	w.turnOn(t, tregSourceNames...)
	w.answers(func(string) tregReply {
		return tregJSON(429, `{"detail":{"error":"sponsored_refused","limit_scope":"team"}}`,
			"X-Treg-Error-Code", "sponsored_refused", "Retry-After", "3600")
	})

	resting := func(source string) *listening.SourceError {
		return stateOf(t, w.Service, source).Backends[0].Resting
	}

	assert.Nil(t, resting(listening.SourceThreads))

	_ = w.search(t, tregPlan([]string{listening.SourceX}, "toll tags"))

	for _, s := range tregSourceNames {
		if r := resting(s); assert.NotNil(t, r, s) {
			assert.Equal(t, listening.CodeLimitReached, r.Code, s)
			assert.Equal(t, tregNow.Add(time.Hour), r.Until, s)
		}
	}

	w.clock.Advance(time.Hour)

	for _, s := range tregSourceNames {
		assert.Nil(t, resting(s), "%s: lifted", s)
	}
}

// Review of PR #3074: a LinkedIn row is a post only by a post's address; a profile's is not evidence of one.
func TestTregReadsOnlyLinkedInPosts(t *testing.T) {
	t.Parallel()

	for path, id := range map[string]string{
		"/posts/example-user_example-activity-7400000000000000001-abcd":                                 "urn:li:activity:7400000000000000001",
		"/feed/update/urn:li:activity:7400000000000000001/":                                             "urn:li:activity:7400000000000000001",
		"/feed/update/urn:li:ugcPost:7400000000000000001":                                               "urn:li:activity:7400000000000000001",
		"/posts/nguy%E1%BB%85n-v%C3%AD-d%E1%BB%A5_v%C3%AD-d%E1%BB%A5-activity-7400000000000000001-abcd": "urn:li:activity:7400000000000000001",
		"/in/example-user":              "",
		"/company/example/posts/":       "",
		"/feed/update/urn:li:member:12": "",
		"/feed/":                        "",
	} {
		w := newTreg(t, true)
		w.turnOn(t, listening.SourceLinkedIn)
		w.answers(func(string) tregReply {
			return tregJSON(200, `{"output":{"posts":[{"url":"https://www.linkedin.com`+path+`","text":"Example",`+
				`"author_name":"Example User","posted_at":"2026-12-20T08:00:00Z"}]},"_treg":{"outcome":"hit"}}`)
		})

		a := w.search(t, tregPlan([]string{listening.SourceLinkedIn}, "toll tags"))
		if id == "" {
			assert.Empty(t, a.Items, path)
			assert.Equal(t, listening.CodeBroken, coverageOf(t, a, listening.SourceLinkedIn).Code, path)

			continue
		}

		if assert.Len(t, a.Items, 1, path) {
			assert.Equal(t, id, a.Items[0].NativeID, path)
		}
	}
}
