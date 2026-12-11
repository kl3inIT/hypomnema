package evalkit

import (
	"errors"
	"sync"
)

// ErrOverBudget is a sample's error once the live run's budget is spent: it is not tried again, and its case takes
// no further sample.
var ErrOverBudget = errors.New("the run's budget is spent")

// Budget is the dollars a live run may spend (-budget), counted from the gateway cost its samples record; a limit of
// 0 is none. Samples already running when it is reached finish, so a run may pass it by what they cost.
type Budget struct {
	limit float64

	mu    sync.Mutex
	spent float64
}

// NewBudget is a budget of limit dollars.
func NewBudget(limit float64) *Budget { return &Budget{limit: limit} }

// Spend counts u's cost.
func (b *Budget) Spend(u Usage) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.spent += u.CostUSD
}

// Spent is the cost counted so far.
func (b *Budget) Spent() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.spent
}

// Over reports whether the limit is reached.
func (b *Budget) Over() bool {
	return b.limit > 0 && b.Spent() >= b.limit
}

// Run is run under the budget: ErrOverBudget without calling it once the limit is reached, and each run's cost, the
// model's and the judge's, counted after it, also when it errs.
func (b *Budget) Run(run func() (Sample, error)) func() (Sample, error) {
	return func() (Sample, error) {
		if b.Over() {
			return Sample{}, ErrOverBudget
		}

		s, err := run()
		b.Spend(s.Transcript.Usage)
		b.Spend(s.JudgeUsage)

		return s, err
	}
}
