package listening

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
)

// tregGate holds treg's free calls inside its limits, over every source, search and live test: treg counts them by
// team, not by tool. The counts are this process's own: a restart starts them at zero, and the free calls agents make
// with treg_call are not in them, so treg's own refusal still decides (issue #3058); what it refuses is kept until it
// lifts.
type tregGate struct {
	mu sync.Mutex
	// calls are when calls were made, in the last hour or today.
	calls []time.Time
	// refused are treg's refusals in force: "" for the whole team, else for the id's.
	refused map[string]*SourceError
	// keys counts the keys saved: a refusal answered to an earlier key is not the new key's (restKeyed).
	keys int
}

func newTregGate() *tregGate { return &tregGate{refused: map[string]*SourceError{}} }

// blocked says why no call may be made now; nil when one may.
func (g *tregGate) blocked(now time.Time, id string, run *Run) *SourceError {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.why(now, id, run)
}

// take counts a call that is about to be made, or says why it may not be; keys is the key it is made with.
func (g *tregGate) take(now time.Time, id string, run *Run) (keys int, f *SourceError) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if f := g.why(now, id, run); f != nil {
		return 0, f
	}

	g.calls = append(g.calls, now)

	if run != nil {
		*tregShare(run)++
	}

	return g.keys, nil
}

func (g *tregGate) why(now time.Time, id string, run *Run) *SourceError {
	wait := func(code Code, until time.Time, format string, args ...any) *SourceError {
		f := Fail(code, format, args...)
		f.Until, f.resting, f.transient = until, true, true

		return f
	}

	for _, scope := range []string{"", id} {
		if f := g.refused[scope]; f != nil && now.Before(f.Until) {
			return wait(f.Code, f.Until, "%s", f.Detail)
		}
	}

	midnight := now.UTC().Truncate(24 * time.Hour)
	hour := now.Add(-time.Hour)

	var kept, inHour []time.Time

	today := 0

	for _, at := range g.calls {
		if at.After(hour) {
			inHour = append(inHour, at)
		}

		if !at.Before(midnight) {
			today++
		}

		if at.After(hour) || !at.Before(midnight) {
			kept = append(kept, at)
		}
	}

	g.calls = kept

	switch {
	case today >= tregDayCalls:
		return wait(CodeLimitReached, midnight.Add(24*time.Hour),
			"social listening made its %d free treg calls of today (UTC)", tregDayCalls)
	case len(inHour) >= tregHourCalls:
		return wait(CodeRateLimited, inHour[len(inHour)-tregHourCalls].Add(time.Hour),
			"social listening made its %d free treg calls of the last hour", tregHourCalls)
	case run != nil && *tregShare(run) >= MaxTregCalls:
		return wait(CodeRateLimited, time.Time{},
			"this search made its %d free treg calls: ask fewer sources or subqueries, or search again", MaxTregCalls)
	default:
		return nil
	}
}

// tregShare counts the calls a search made; read and written under the gate's lock.
func tregShare(run *Run) *int {
	n, _ := run.Value("treg", func() any { return new(int) }).(*int)

	return n
}

// newKey forgets what treg refused to the key before; the counts stay, treg's limits being the team's.
func (g *tregGate) newKey() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.keys++
	clear(g.refused)
}

// refusal is an answer that is no search: a status treg or a provider failed with, or a route that stopped before
// every provider was asked, which treg answers with 200; nil for a search. treg's own text is not passed on, since it
// offers paid calls.
func (g *tregGate) refusal(ans treg.Answer, id string, keys int, now time.Time) *SourceError {
	var said struct {
		Detail struct {
			Error string `json:"error"`
			Scope string `json:"limit_scope"`
		} `json:"detail"`
		Treg struct {
			Scope string `json:"limit_scope"`
		} `json:"_treg"`
	}

	// A body that is not treg's leaves the status alone to say what happened.
	_ = json.Unmarshal([]byte(ans.Body), &said)

	until := time.Time{}
	if ans.RetryAfterS > 0 {
		until = now.Add(time.Duration(ans.RetryAfterS) * time.Second)
	}

	code := said.Detail.Error
	if !tregError.MatchString(code) {
		code = ""
	}

	fail := func(c Code) *SourceError {
		return Fail(c, "%s", strings.TrimSpace("treg answered "+http.StatusText(ans.Status)+" "+code))
	}
	passing := func(f *SourceError) *SourceError {
		f.transient = true

		return f
	}

	switch {
	case ans.Status == http.StatusOK && ans.Note != "":
		return g.limited(said.Treg.Scope, id, keys, until, now, "treg stopped before every provider was asked: ")
	case ans.Status >= 200 && ans.Status < 300:
		return nil
	case ans.Status == http.StatusTooManyRequests && ans.Note != "":
		return g.limited(said.Detail.Scope, id, keys, until, now, "")
	case ans.Status == http.StatusTooManyRequests:
		f := passing(fail(CodeRateLimited))
		f.Until = until

		return f
	case ans.Status == http.StatusPaymentRequired || code == "sponsored_over_cap":
		return tregDearer("")
	case ans.Status == http.StatusBadRequest && strings.HasPrefix(code, "sponsored_"),
		ans.Status == http.StatusUnauthorized, ans.Status == http.StatusForbidden:
		return fail(CodeRefused)
	case ans.Status == http.StatusRequestTimeout, ans.Status == http.StatusGatewayTimeout:
		return passing(fail(CodeTimeout))
	case ans.Status >= 500:
		return passing(fail(CodeBroken))
	default:
		// A 404 or 422 is about the call, not the search's words, so the source's other backends are still asked.
		return fail(CodeBroken)
	}
}

// limited is treg's own limit by its scope: too many calls at once, the tool's allowance or the team's, or, without a
// scope, a provider dearer than a free call covers.
func (g *tregGate) limited(scope, id string, keys int, until, now time.Time, stopped string) *SourceError {
	switch scope {
	case "concurrency":
		if until.IsZero() {
			until = now.Add(5 * time.Second)
		}

		f := Fail(CodeRateLimited, "%s", stopped+"too many free treg calls at once")
		// The next call waits its turn, tregGap away: the backend does not rest, and a longer wait is every source's.
		f.Until, f.transient, f.pathRest = until, true, true

		if until.Sub(now) > tregGap {
			g.keep("", keys, f)
		}

		return f
	case "endpoint", "team":
		if until.IsZero() {
			until = now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
		}

		what, of := "treg's free allowance is used up", ""
		if scope == "endpoint" {
			what, of = "this tool's free treg allowance is used up", id
		}

		f := Fail(CodeLimitReached, "%s", stopped+what)
		f.Until, f.transient = until, true
		g.keep(of, keys, f)

		return f
	default:
		return tregDearer(stopped)
	}
}

func tregDearer(stopped string) *SourceError {
	f := Fail(CodeLimitReached, "%s", stopped+"the next provider costs more than a free treg call covers")
	f.transient, f.pathRest = true, true

	return f
}

func (g *tregGate) keep(scope string, keys int, f *SourceError) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.keys == keys {
		g.refused[scope] = f
	}
}

// tregFailure is the code treg's backend failed with, or rests for, among a stream's attempts; empty when it did not.
func tregFailure(tried []Attempt) Code {
	for _, a := range tried {
		if a.Backend == BackendTreg && a.Result != resultOK && a.Result != string(CodeNoResults) {
			return Code(a.Result)
		}
	}

	return ""
}

// tregFix is the step for a failure of treg's backend: treg, its key or its limits, never the source or the owner's
// account (Fix). until zero: the search's own share, or a limit since lifted.
func tregFix(source string, code Code, until time.Time) string {
	name, at := Label(source), atTime(until)

	switch code {
	case CodeRefused:
		return "treg.to refused the key or this free call. Put a new treg key in place on the Social listening page, or " +
			"test " + name + " again" + restWhen(until, " later") + "."
	case CodeRateLimited:
		if at == "" {
			return "The free treg.to calls of this search or this hour are used. " + name + " is asked through treg " +
				"again on a later search; one with fewer sources or subqueries reads more of each."
		}

		return "treg.to's free calls are used for now. " + name + " is asked through treg again" + at + " by itself."
	case CodeLimitReached:
		if at == "" {
			return "treg.to's free calls did not cover this search. " + name + " is asked through treg again on the " +
				"next search; its free allowance comes back at 00:00 UTC."
		}

		return "treg.to's free allowance is used up. It comes back" + at + " by itself."
	case CodeTimeout:
		return "treg.to did not answer in time, which is no sign that it is broken. It is asked again in a minute."
	case CodeNoResults:
		return "treg.to found nothing for " + name + "'s live test, a search that always has results. Test it again later."
	default:
		return "treg.to did not give " + name + "'s posts as it usually does. Test it again; if it stays broken, the " +
			"treg backend needs fixing."
	}
}
