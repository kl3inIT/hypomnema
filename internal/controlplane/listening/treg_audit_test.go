package listening

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPFailure410GoneIsBroken(t *testing.T) {
	t.Parallel()

	f := HTTPFailure(http.StatusGone, http.Header{}, time.Now())
	require.NotNil(t, f)
	assert.Equal(t, CodeBroken, f.Code, "410 Gone is a discontinued endpoint, not a clean target-absent 404")
}

func TestPlanRejectsNonFiniteWeights(t *testing.T) {
	t.Parallel()

	svc := New(Config{Platforms: []Platform{{Name: SourceWeb, Backends: []Backend{{Name: "stub", Host: "stub"}}}}})

	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		_, err := svc.check(Plan{
			Topic:         "test",
			Sources:       []string{SourceWeb},
			SourceWeights: map[string]float64{SourceWeb: bad},
			Subqueries:    []Subquery{{Query: "hello"}},
		}, nil)
		require.ErrorIs(t, err, ErrInvalid)

		_, err = svc.check(Plan{
			Topic:      "test",
			Sources:    []string{SourceWeb},
			Subqueries: []Subquery{{Query: "hello", Weight: bad}},
		}, nil)
		require.ErrorIs(t, err, ErrInvalid)
	}
}

func TestPacerReadCanceledSleepDoesNotAdvanceCadence(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	var sleeps []time.Duration
	failFirstSleep := true
	p := NewPacer(func() time.Time { return now }, func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		if failFirstSleep {
			failFirstSleep = false

			return context.Canceled
		}

		now = now.Add(d)

		return nil
	})

	cad := Cadence{Gap: time.Second, Every: 2, Cooldown: 10 * time.Second}

	// Read #1 succeeds (reads=1).
	done, err := p.Read(t.Context(), "example.com", cad)
	require.NoError(t, err)
	done()

	// Read #2 is canceled during sleep; reads must stay 1.
	_, err = p.Read(t.Context(), "example.com", cad)
	require.ErrorIs(t, err, context.Canceled)

	// Next Read is still #2 (gap = 1s, not cooldown 11s).
	done, err = p.Read(t.Context(), "example.com", cad)
	require.NoError(t, err)
	done()

	// Read #3 triggers the Every=2 cooldown (gap + cooldown = 11s).
	done, err = p.Read(t.Context(), "example.com", cad)
	require.NoError(t, err)
	done()

	require.Equal(t, []time.Duration{time.Second, time.Second, 11 * time.Second}, sleeps)
}

func TestXParseMissingInstructionsIsBroken(t *testing.T) {
	t.Parallel()

	var xr xReader
	_, _, err := xr.parse([]byte(`{"data":{}}`))
	require.Error(t, err)
	assert.Equal(t, CodeBroken, AsFailure(err).Code)

	// Explicit empty instructions array is a clean empty page.
	emptyPage := `{"data":{"search_by_raw_query":{"search_timeline":{"timeline":{"instructions":[]}}}}}`
	tweets, _, err := xr.parse([]byte(emptyPage))
	require.NoError(t, err)
	assert.Empty(t, tweets)
}

func TestRedditJSONMissingEnvelopeIsBroken(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"unexpected": true}`))
	}))
	defer srv.Close()

	b := redditJSONBackend(Endpoints{RedditURL: srv.URL}, srv.Client())
	_, err := b.Search(t.Context(), Request{
		Query: "test",
		From:  time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		To:    time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		Limit: 5,
	})
	require.Error(t, err)
	assert.Equal(t, CodeBroken, AsFailure(err).Code)
}

func TestVerifyOpen403ReturnsBlockError(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NotEqual(t, redditUserAgent, r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	mr := museReader{client: srv.Client()}
	_, err := mr.open(t.Context(), Request{}, srv.URL+"/post/1", time.Second)
	require.Error(t, err)

	var blk *blockError
	assert.ErrorAs(t, err, &blk, "HTTP 403 must stop the host lane")
}

// Review of PR #3074: a search's coverage and Settings give one step when treg and TikTok both refuse: the account's,
// else its own route's, else treg's.
func TestTikTokRefusalHasOneFix(t *testing.T) {
	t.Parallel()

	refused := func(backend string) Attempt { return Attempt{Backend: backend, Result: string(CodeRefused)} }

	for want, tried := range map[string][]Attempt{
		"sign in again": {refused(BackendTreg), refused(BackendWebAPI), refused(BackendYtDlp)},
		"yt-dlp":        {refused(BackendTreg), refused(BackendYtDlp)},
		"treg key":      {refused(BackendTreg)},
	} {
		c := Coverage{Source: SourceTikTok, Streams: []Stream{{Code: CodeRefused, Tried: tried}}}.settle()
		assert.Contains(t, c.Fix, want)
		assert.Equal(t, c.Fix, coverageReading(c).fix())
	}
}
