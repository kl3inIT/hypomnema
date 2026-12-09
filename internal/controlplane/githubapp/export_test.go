package githubapp

import "time"

// SetNow overrides the App's clock in tests.
func (a *App) SetNow(now func() time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.now = now
}
