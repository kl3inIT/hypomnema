package listening

import "context"

// WithoutTopic is withoutTopic, for the tests that compare texts as clustering does.
var WithoutTopic = withoutTopic

// SignWBI is signWBI, for the test that checks it against the reference's values.
var SignWBI = signWBI

// RestKeyed, KeyGeneration and RestOf are the keyed backends' rests, for the test of a key replaced while a call's
// failure is rested (review round 2 of PR #1385).
var (
	RestKeyed     = (*Service).restKeyed
	KeyGeneration = (*Service).keyGeneration
	RestOf        = (*Service).restOf
)

// Named says the source has a name of its own in Label, not its id capitalised.
func Named(source string) bool {
	_, ok := labels[source]

	return ok
}

// Relevance is relevance, for the tests that compare it with last30days' token_overlap_relevance.
var Relevance = relevance

// AuditOf is audit, for the tests that audit the items a route gives (issue #1610).
var AuditOf = audit

// Body is the text an item keeps for its full read, for the tests of the dedupe's merge (issue #1610).
func Body(it Item) string { return it.body }

// WithBody is the item with the text it keeps for its full read, as inWindow keeps it.
func WithBody(it Item) Item {
	it.body = it.Text

	return it
}

// NotReadyInTurn is what each read that asks the account's state again inside its turn answers when source's account
// is not ready there: Request.turn (the Chinese sites' reads), linkedInSearch and tiktokCall (issue #1618).
func NotReadyInTurn(ctx context.Context, s *Service, source string) map[string]*SourceError {
	r := Request{Session: s.session(source)}
	_, tiktok := tiktokCall(ctx, r, nil, "")
	out := map[string]*SourceError{"tiktok": tiktok, "turn": nil, "linkedin": nil}

	if _, err := r.turn(ctx, "", Cadence{}); err != nil {
		out["turn"] = AsFailure(err)
	}

	if _, err := linkedInSearch(ctx, r); err != nil {
		out["linkedin"] = AsFailure(err)
	}

	return out
}

// Unset says the failure is a setup never done (SourceError.unset).
func Unset(f *SourceError) bool { return f != nil && f.unset }

// The treg backend's ids and limits, for the tests of issue #3058.
const (
	TregHourCalls   = tregHourCalls
	TregDayCalls    = tregDayCalls
	TregSearchCalls = tregSearchCalls
)

// TregIDs are the ids of every call the treg backend can make, by source.
func TregIDs() map[string]string {
	out := map[string]string{}
	for source, t := range tregSources {
		out[source] = t.id
	}

	return out
}

// TregCallOf sends one call with an id of the test's choosing.
func TregCallOf(ctx context.Context, c Treg, id string) error {
	_, err := tregCall(ctx, c, id, tregSource{}, Request{})

	return err
}

// RecordReading keeps a reading of source, passed or failed, as a search or a live test does.
func RecordReading(ctx context.Context, s *Service, source string, passed bool) {
	r := sourceRead{source: source, result: resultPassed, items: 1}
	if !passed {
		r = sourceRead{source: source, result: resultFailed, code: CodeBroken, detail: "broken", backend: BackendTreg}
	}

	s.record(ctx, r)
}

// SignedBackend is the backend that reads a source as its account.
func SignedBackend(source string) string {
	for _, p := range SignedSources(Endpoints{}, nil) {
		if p.Name == source {
			return p.Signed.Backend
		}
	}

	return ""
}
