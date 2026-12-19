package subscription

import (
	"slices"
	"time"
)

// PollWithoutWaiting makes a device login poll again at once, so a test does
// not wait the seconds the authorization server asks for.
func (c *Codex) PollWithoutWaiting() {
	c.after = func(time.Duration) <-chan time.Time {
		now := make(chan time.Time)
		close(now)

		return now
	}
}

// RefreshWithoutWaiting makes the pause between two accounts' refreshes end
// at once and records how long each pause was meant to be.
func (s *Service) RefreshWithoutWaiting(pauses *[]time.Duration) {
	s.after = func(d time.Duration) <-chan time.Time {
		*pauses = append(*pauses, d)

		now := make(chan time.Time)
		close(now)

		return now
	}
}

// PollWithoutWaiting makes the wait for a new project's operation end at once.
func (a *Antigravity) PollWithoutWaiting() {
	a.after = func(time.Duration) <-chan time.Time {
		now := make(chan time.Time)
		close(now)

		return now
	}
}

// ReadLimitsFrom makes the limits of a Codex account be read from a test's
// server in ChatGPT's place.
func (c *Codex) ReadLimitsFrom(base string) { c.usageBase = base }

// WaitForListsAtMost bounds the wait for an account's first list of models in flight.
func (s *Service) WaitForListsAtMost(d time.Duration) {
	s.servedWait = d
}

// BetweenAccountsAndLists runs f in TokenFor between reading the accounts and what is known of their lists.
func (s *Service) BetweenAccountsAndLists(f func()) {
	s.afterAccounts = f
}

// ForgetModel takes a model off an account's last list of models, as a newer reading without it would.
func (s *Service) ForgetModel(accountID, model string) {
	s.servedMu.Lock()
	defer s.servedMu.Unlock()

	r := s.served[accountID]
	r.models = slices.DeleteFunc(slices.Clone(r.models), func(m ServedModel) bool { return m.Name == model })
	s.served[accountID] = r
}

// AntigravityClientSecret is the IDE's client secret, so a fake Google can
// check the token request carries it.
const AntigravityClientSecret = antigravityClientSecret

// GoogleAIUltraDefaultClientID and GoogleAIUltraDefaultClientSecret expose the
// decoded built-in Desktop OAuth client for tests.
var (
	GoogleAIUltraDefaultClientID     = googleAIUltraDefaultClientID
	GoogleAIUltraDefaultClientSecret = googleAIUltraDefaultClientSecret
)
