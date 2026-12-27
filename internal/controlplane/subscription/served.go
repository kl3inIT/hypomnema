package subscription

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"time"
)

// servedKept is how long a reading of the models an account is served is given again, and servedRetry how long
// after a failed reading the vendor is asked again. omp reads an account's roster once per discovery and keeps it
// (packages/catalog/src/discovery/antigravity.ts); a model's window changes rarely. servedWait bounds how long a
// caller waits for an account's first reading that another caller has started.
const (
	servedKept  = time.Hour
	servedRetry = 5 * time.Minute
	servedWait  = 30 * time.Second
	// servedUnknownRetry is when a request for a model is to be tried again while an account's list it may be on is
	// not known yet: under a minute, so that a Codex client retries it rather than ending its turn
	// (modelgateway.codexWaitsUpTo).
	servedUnknownRetry = 30 * time.Second
)

// perAccount are the runtimes whose vendor lists each account's own models (issue #814): what they are served is the
// union of every account's list, and a request for a model goes only to the accounts whose list has it (TokenFor).
// omp unions the per-account catalogs of Antigravity and Codex and records which account serves each model
// (packages/catalog/src/provider-models/google.ts and special.ts unionCodexModels, account-access.ts), and
// CLIProxyAPI registers each Antigravity and Codex auth's own models and routes a model only to an auth that has it
// (sdk/cliproxy/service_models.go, sdk/cliproxy/auth/conductor_selection.go authSupportsRouteModel). Claude is not
// one: neither reads an Anthropic list per account (CLIProxyAPI gives every Claude auth the same list), and its list
// does not name every model it serves (models.go), so a Claude runtime is served what its first account that answers
// is, and its requests go to any account, as before.
var perAccount = map[string]bool{"antigravity": true, "codex": true}

// servedReading is the last reading of the models one account is served, in the vendor's order, with each one's
// window and largest output.
type servedReading struct {
	models []ServedModel
	at     time.Time
	tried  time.Time
	// reading is closed when the read in flight ends; nil when none is.
	reading chan struct{}
	// failed says the last read that ended did not answer.
	failed bool
}

// servedView is what a runtime's usable accounts are served, read from each account's own reading (issue #814).
type servedView struct {
	// names are the models, in the accounts' order, each once (issue #623).
	names []string
	// limits are each model's window and largest output, and wires the API each is served on (issue #854), from the
	// first account that serves it and gives them.
	limits map[string][2]int64
	wires  map[string]string
	// free are the models the vendor's list prices 0 (OpenCode Go, issue #1424).
	free map[string]bool
	// displays are the models' full names the vendor's list gives (Qoder, issue #1750).
	displays map[string]string
	// efforts are the models' effort levels the vendor's list gives (OpenCode Go, issue #2661).
	efforts map[string][]string
	// known says at least one account's models were read, and reading that a usable account's first reading is
	// still in flight: until it ends, the list is not given, so that no model is left out of it (issue #814).
	known   bool
	reading bool
	// read is when the latest of the lists it was made from was read (ServedList).
	read time.Time
}

type listDeadlineKey struct{}

// WithListDeadline bounds how long a request waits for the accounts' lists of models being read: one deadline for the
// whole request, however many picks and fallbacks it makes (issue #814).
func WithListDeadline(ctx context.Context, deadline time.Time) context.Context {
	return context.WithValue(ctx, listDeadlineKey{}, deadline)
}

// ListDeadline is the deadline WithListDeadline gave ctx; ok is false when none was given.
func ListDeadline(ctx context.Context) (deadline time.Time, ok bool) {
	deadline, ok = ctx.Value(listDeadlineKey{}).(time.Time)

	return deadline, ok
}

// ServedList is ServedNames with when the latest list it was made from was read, so that a caller counts a reading
// once however often it asks (issue #814).
func (s *Service) ServedList(ctx context.Context, runtime string) (names []string, read time.Time, ok bool) {
	v := s.servedOf(ctx, runtime)
	if v.reading {
		return nil, time.Time{}, false
	}

	return v.names, v.read, v.known
}

// OnFirstList tells first the runtime of an account whose first list of models was just read, so that the providers'
// models are brought up to date then rather than at the next hourly reading (issue #814). It runs on its own.
func (s *Service) OnFirstList(first func(runtime string)) {
	s.servedMu.Lock()
	defer s.servedMu.Unlock()

	s.firstList = first
}

// ServedLimits gives the context window and largest output the vendor serves a model with under a runtime's
// accounts (issue #587): the first usable account whose models, read as omp reads maxTokens and maxOutputTokens from
// fetchAvailableModels, have it says (omp packages/catalog/src/provider-models/account-access.ts, where the first
// catalog to list a model supplies its spec; issue #814). ok is false when nothing is known.
func (s *Service) ServedLimits(ctx context.Context, runtime, model string) (window, output int64, ok bool) {
	l, ok := s.servedOf(ctx, runtime).limits[model]

	return l[0], l[1], ok
}

// ServedWire is the API the vendor serves a model on under a runtime's accounts (issue #854), read as ServedLimits
// reads. ok is false when nothing is known.
func (s *Service) ServedWire(ctx context.Context, runtime, model string) (wire string, ok bool) {
	wire, ok = s.servedOf(ctx, runtime).wires[model]

	return wire, ok
}

// ServedFree says the vendor gives a model free under a runtime's accounts: its list, read as ServedLimits reads, prices
// it 0 in and out (OpenCode Go, issue #1424; opencode console/api/models.mdx "`0` means free", omniroute
// open-sse/executors/opencodeFreeTierContract.ts). A model of no price, or of no list known, is not free: a name
// ending in -free alone says nothing.
func (s *Service) ServedFree(ctx context.Context, runtime, model string) bool {
	return s.servedOf(ctx, runtime).free[model]
}

// ServedFreeKnown is ServedFree with whether the vendor's list has the model at all, so that a caller can tell a
// model the list prices from one it does not name (OpenRouter's catalog, issue #2684).
func (s *Service) ServedFreeKnown(ctx context.Context, runtime, model string) (free, known bool) {
	free, known = s.servedOf(ctx, runtime).free[model]

	return free, known
}

// ServedFreeNames are the models the vendor's list gives free under a runtime's accounts, in its order (issue #2684).
func (s *Service) ServedFreeNames(ctx context.Context, runtime string) []string {
	v := s.servedOf(ctx, runtime)

	var names []string

	for _, name := range v.names {
		if v.free[name] {
			names = append(names, name)
		}
	}

	return names
}

// ServedDisplayName is a model's full name as the vendor's list gives it under a runtime's accounts (Qoder's
// display_name, issue #1750), read as ServedLimits reads. ok is false when the list gives none.
func (s *Service) ServedDisplayName(ctx context.Context, runtime, model string) (name string, ok bool) {
	name, ok = s.servedOf(ctx, runtime).displays[model]

	return name, ok
}

// ServedEfforts are a model's effort levels as the vendor's list gives them under a runtime's accounts (OpenCode Go,
// issue #2661), read as ServedLimits reads. ok is false when the list gives none.
func (s *Service) ServedEfforts(ctx context.Context, runtime, model string) (efforts []string, ok bool) {
	efforts, ok = s.servedOf(ctx, runtime).efforts[model]

	return slices.Clone(efforts), ok
}

// ServedNames are the models the vendor serves a runtime's accounts, by name: for a runtime whose vendor lists each
// account's own (perAccount), those of every usable account, each read and kept as ServedLimits reads them; for
// another, those of its first usable account that answers (issue #623). ok is false when nothing is known: no
// account, none ever answered, or an account's first list is still being read.
func (s *Service) ServedNames(ctx context.Context, runtime string) (names []string, ok bool) {
	v := s.servedOf(ctx, runtime)
	if v.reading {
		return nil, false
	}

	return v.names, v.known
}

// servedOf is what the usable accounts of a runtime are served, each account's list read when it is due.
func (s *Service) servedOf(ctx context.Context, runtime string) servedView {
	accounts, err := s.List(ctx)
	if err != nil {
		return servedView{}
	}

	deadline := s.listsWaitedUntil(ctx)

	if !perAccount[runtime] {
		return s.firstServed(ctx, runtime, accounts, deadline)
	}

	v := newServedView()

	// An account whose reading failed adds what it was last read to serve, or nothing; it hides no other's (omp
	// packages/catalog/src/provider-models/google.ts keeps a catalog it could not read again and skips an account
	// that is refused). A request limited to some accounts (WithAccounts) reads theirs alone: no other is called.
	for _, r := range s.startReadings(ctx, runtime, chosen(ctx, usable(accounts, runtime))).wait(ctx, deadline) {
		if r.at.IsZero() {
			v.reading = v.reading || r.reading != nil

			continue
		}

		v.add(r)
	}

	return v
}

// listsWaitedUntil is the one deadline for a request's reading of the lists, however many accounts' are being read, and
// no later than the request's own (WithListDeadline; issue #814).
func (s *Service) listsWaitedUntil(ctx context.Context) time.Time {
	deadline := time.Now().Add(s.servedWait)
	if d, ok := ListDeadline(ctx); ok && d.Before(deadline) {
		return d
	}

	return deadline
}

// startedReadings are the readings of some accounts' lists, those that were due started.
type startedReadings struct {
	s        *Service
	accounts []Account
	// done, by account, is closed when a read a caller may wait for ends; nil when there is none.
	done []<-chan struct{}
	// first says one is of an account whose list was neither read nor refused yet.
	first bool
}

// startReadings starts the read of each account's list that is due, all at the same time, as Bifrost lists the models
// of a provider's keys (transports/bifrost-http/server/server.go:2101-2138 at d53e3f8).
func (s *Service) startReadings(ctx context.Context, runtime string, accounts []Account) startedReadings {
	out := startedReadings{s: s, accounts: accounts, done: make([]<-chan struct{}, len(accounts))}

	for i, a := range accounts {
		var first bool

		out.done[i], first = s.startReading(ctx, runtime, a.ID)
		out.first = out.first || first
	}

	return out
}

// waitedAgain has a pick for model wait too for the lists that were read before and are being read again, by whichever
// request started it, as startReading leaves them out: those of accounts that were not tried (skip) and whose last
// list lacks model, or that Google wants verified: the only ones the read can add (review of PR #3019). A list of
// models asked for (servedOf) goes on with the last reading.
func (s *Service) waitedAgain(r startedReadings, model string, skip []string) {
	s.servedMu.Lock()
	defer s.servedMu.Unlock()

	for i, a := range r.accounts {
		last := s.served[a.ID]
		if r.done[i] != nil || last.reading == nil || slices.Contains(skip, a.ID) {
			continue
		}

		if !last.has(model) || a.Verification != nil {
			r.done[i] = last.reading
		}
	}
}

// heldBack are the accounts a pick for model does not take before the lists r waits for are read, and waits says it takes
// none: the read may keep the conversation on its account (home), or no account of known, those whose last list has
// model, is left (review of PR #3019). An account is held back
//   - while its own list is being read, when Google wants it verified: the read takes its one retry
//     (CheckVerification);
//   - in reserve, when this request started a read (started): it serves only when no other can, and another may.
//
// The conversation also waits for its account's own list when the last one lacks model, or when the account's token is
// due: the read refreshes it too, and one refresh that fails would move the conversation.
func (s *Service) heldBack(
	r startedReadings, model, home string, known []Account, skip []string, started bool,
) (held []string, waits bool) {
	now := s.clock.Now()
	left := false

	for i, a := range r.accounts {
		if slices.Contains(skip, a.ID) {
			continue
		}

		read := r.done[i] != nil
		serves := slices.ContainsFunc(known, func(k Account) bool { return k.ID == a.ID })
		holds := read && a.Verification != nil || started && s.standingOf(a.Runtime, a.ID, model, now).reserve

		if holds {
			held = append(held, a.ID)
		}

		left = left || serves && !holds
		waits = waits || a.ID == home && (holds || read && (!serves || s.tokenDue(a)))
	}

	return held, waits || !left
}

// pending says a read may be waited for.
func (r startedReadings) pending() bool {
	return slices.ContainsFunc(r.done, func(done <-chan struct{}) bool { return done != nil })
}

// wait waits for the reads until deadline and gives each account's reading as it then is.
func (r startedReadings) wait(ctx context.Context, deadline time.Time) []servedReading {
	out := make([]servedReading, len(r.accounts))
	for i, a := range r.accounts {
		out[i] = r.s.readingAfter(ctx, a.ID, r.done[i], deadline)
	}

	return out
}

// firstServed is what a runtime whose list is not each account's own (Claude, OpenCode Go) is served, as main read it
// (issue #623): the last list answered, kept for servedKept and then replaced only by a newer answer, from its
// first usable account that answers. Until one does, whatever accounts are disabled or fail, the last list stays.
func (s *Service) firstServed(
	ctx context.Context, runtime string, accounts []Account, deadline time.Time,
) servedView {
	s.servedMu.Lock()
	good, ok := s.firstGood[runtime]
	s.servedMu.Unlock()

	if ok && s.clock.Now().Sub(good.read) < servedKept {
		return good
	}

	for _, a := range chosen(ctx, usable(accounts, runtime)) {
		r := s.reading(ctx, runtime, a.ID, deadline)
		if !r.answered() || (ok && !r.at.After(good.read)) {
			continue
		}

		v := newServedView()
		v.add(r)

		s.servedMu.Lock()
		if current, kept := s.firstGood[runtime]; !kept || v.read.After(current.read) {
			s.firstGood[runtime] = v
		}
		s.servedMu.Unlock()

		return v
	}

	return good
}

func newServedView() servedView {
	return servedView{
		limits: map[string][2]int64{}, wires: map[string]string{}, free: map[string]bool{}, displays: map[string]string{},
		efforts: map[string][]string{},
	}
}

// add adds what one account is served.
func (v *servedView) add(r servedReading) {
	v.known = true

	if r.at.After(v.read) {
		v.read = r.at
	}

	for _, m := range r.models {
		if !slices.Contains(v.names, m.Name) {
			v.names = append(v.names, m.Name)
		}

		if _, given := v.limits[m.Name]; !given && (m.Window > 0 || m.Output > 0) {
			v.limits[m.Name] = [2]int64{m.Window, m.Output}
		}

		if _, given := v.wires[m.Name]; !given && m.Wire != "" {
			v.wires[m.Name] = m.Wire
		}

		if _, given := v.free[m.Name]; !given {
			v.free[m.Name] = m.Free
		}

		if _, given := v.displays[m.Name]; !given && m.DisplayName != "" {
			v.displays[m.Name] = m.DisplayName
		}

		if _, given := v.efforts[m.Name]; !given && len(m.Efforts) > 0 {
			v.efforts[m.Name] = m.Efforts
		}
	}
}

// servers are the accounts among ofRuntime whose last list has model, and unknown says one's list was never read,
// all as known at one moment.
func (s *Service) servers(ofRuntime []Account, model string) (servers []Account, unknown bool) {
	s.servedMu.Lock()
	defer s.servedMu.Unlock()

	for _, a := range ofRuntime {
		r := s.served[a.ID]

		switch {
		case r.at.IsZero():
			unknown = true
		case r.has(model):
			servers = append(servers, a)
		}
	}

	return servers, unknown
}

// answered says the account's last try to read its list answered: it is the reading kept.
func (r servedReading) answered() bool {
	return !r.at.IsZero() && !r.at.Before(r.tried)
}

// hasModel says an account's last list has model.
func (s *Service) hasModel(accountID, model string) bool {
	s.servedMu.Lock()
	defer s.servedMu.Unlock()

	return s.served[accountID].has(model)
}

// has says the last list has model.
func (r servedReading) has(model string) bool {
	return slices.ContainsFunc(r.models, func(m ServedModel) bool { return m.Name == model })
}

// reading is the last reading of the models an account is served, read again when it is older than servedKept and
// the last try is older than servedRetry. A reading that fails keeps the last one. The read runs on its own; the
// caller that starts it waits for it until deadline, and so does any caller while the account's first reading is in
// flight; then the reading as it is is given. A caller reading several accounts gives them one deadline (servedOf).
// When a read of an account with no list yet ends, answered or not, firstList is told, so that the providers' models
// are brought up to date then (issue #814).
func (s *Service) reading(ctx context.Context, runtime, accountID string, deadline time.Time) servedReading {
	done, _ := s.startReading(ctx, runtime, accountID)

	return s.readingAfter(ctx, accountID, done, deadline)
}

// startReading starts the read of an account's list when it is due. done is closed when the read the caller may wait
// for ends (reading), nil when there is none; first says the account's list was neither read nor refused before it.
func (s *Service) startReading(ctx context.Context, runtime, accountID string) (done <-chan struct{}, first bool) {
	now := s.clock.Now()

	s.servedMu.Lock()
	defer s.servedMu.Unlock()

	r := s.served[accountID]
	first = r.at.IsZero() && !r.failed

	switch {
	case r.reading != nil && r.at.IsZero():
		return r.reading, first
	case r.reading == nil && now.Sub(r.at) >= servedKept && now.Sub(r.tried) >= servedRetry:
		ends := make(chan struct{})
		r.tried, r.reading = now, ends
		s.served[accountID] = r

		go s.read(withoutAccountsRead(context.WithoutCancel(ctx)), runtime, accountID, now, ends)

		return ends, first
	default:
		return nil, false
	}
}

// readingAfter is an account's reading once done is closed, the deadline passed or ctx ended.
func (s *Service) readingAfter(
	ctx context.Context, accountID string, done <-chan struct{}, deadline time.Time,
) servedReading {
	if done != nil {
		wait := time.NewTimer(time.Until(deadline))
		defer wait.Stop()

		select {
		case <-done:
		case <-wait.C:
		case <-ctx.Done():
		}
	}

	s.servedMu.Lock()
	defer s.servedMu.Unlock()

	return s.served[accountID]
}

// read reads an account's list of models and keeps it (reading).
func (s *Service) read(ctx context.Context, runtime, accountID string, started time.Time, done chan struct{}) {
	asked := time.Now()

	models, err := s.Models(ctx, accountID)
	if err != nil {
		s.logModelsFailed(ctx, runtime, accountID, time.Since(asked), err)
	}

	// Reading the list may have refreshed the account's token, or found its login refused (issue #1595): a request
	// waiting for it reads the accounts again (accountsRead).
	s.listsRead.Add(1)

	s.servedMu.Lock()

	r := s.served[accountID]
	unknown := r.at.IsZero()

	// A reading Reread took meanwhile is newer and stays.
	if err == nil && !started.Before(r.at) {
		r.models, r.at = models, started
	}

	r.reading, r.failed = nil, err != nil
	s.served[accountID] = r
	close(done)

	tell := s.firstList
	s.servedMu.Unlock()

	if unknown && tell != nil {
		tell(runtime)
	}
}

// logModelsFailed logs a list of models that was not read by the vendor's status and the kind of failure: the error's
// text may repeat the vendor's words.
func (s *Service) logModelsFailed(ctx context.Context, runtime, accountID string, took time.Duration, err error) {
	var (
		refused   *vendorStatusError
		verify    *VerificationError
		transport net.Error
	)

	status, reason := 0, "failed"

	switch {
	case errors.As(err, &verify):
		reason = "verification"
	case errors.As(err, &refused):
		status, reason = refused.status, "refused"
	case errors.As(err, &transport) && transport.Timeout():
		reason = "timeout"
	case errors.As(err, &transport):
		reason = "transport"
	}

	s.logger.WarnContext(ctx, "an account's list of models was not read",
		slog.String("event", "subscription.models_failed"), slog.String("account_id", accountID),
		slog.String("runtime", runtime), slog.Int("status", status), slog.String("reason", reason),
		slog.Int64("duration_ms", took.Milliseconds()))
}

// Reading is what Reread read of an account again.
type Reading struct {
	Runtime string
	// ListsModels says the account's vendor lists its models; Models is the list read, or ModelsErr why it was not.
	ListsModels bool
	Models      []ServedModel
	ModelsErr   error
	// ReadsLimits says the account's vendor gives its limits; Limits is the reading, or LimitsErr why there is none.
	ReadsLimits bool
	Limits      Limits
	LimitsErr   error
}

// Reread reads an account's list of models and its limits now, whatever the age of the last reading: an account
// that holds a key has no token to refresh (HoldsKey), so `accounts refresh` and adding the account read it instead
// (issue #1752), as 9router-go fills a Qoder connection's catalog as soon as the connection is saved
// (internal/handlers/oauth/device_qoder_catalog.go) and reads it live when the connection's models are asked
// (internal/handlers/dashboard/connections.go, fetchQoderCatalogModels). The list read is the account's reading from then on, and its runtime's list
// when that is not each account's own (firstServed), so the providers are made it at once (VendorModels.UpdateRuntime).
// A part that cannot be read keeps what was known and says why; only an account that is not there is an error.
func (s *Service) Reread(ctx context.Context, id string) (Reading, error) {
	ctx = WithAccount(ctx, id)

	a, err := s.Get(ctx, id)
	if err != nil {
		return Reading{}, err
	}

	out := Reading{Runtime: a.Runtime}

	if _, ok := s.vendors[a.Runtime].(ModelLister); ok {
		out.ListsModels = true
		out.Models, out.ModelsErr = s.Models(ctx, id)

		if out.ModelsErr == nil {
			s.keepReading(a.Runtime, id, out.Models)
		}
	}

	if _, ok := s.vendors[a.Runtime].(LimitReader); ok {
		out.ReadsLimits = true
		out.Limits, out.LimitsErr = s.Limits(ctx, id, true)
	}

	return out, nil
}

// keepReading makes models the account's last reading, read now, and its runtime's list when that is not each
// account's own.
func (s *Service) keepReading(runtime, accountID string, models []ServedModel) {
	now := s.clock.Now()

	s.servedMu.Lock()
	defer s.servedMu.Unlock()

	r := s.served[accountID]
	r.models, r.at, r.tried, r.failed = models, now, now, false
	s.served[accountID] = r

	if perAccount[runtime] {
		return
	}

	v := newServedView()
	v.add(r)

	if current, kept := s.firstGood[runtime]; !kept || !v.read.Before(current.read) {
		s.firstGood[runtime] = v
	}
}
