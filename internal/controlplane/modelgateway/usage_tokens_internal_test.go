package modelgateway

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The first-request percentiles are the starting-cost query's (docs/research/2026-12-09-starting-cost.md):
// statistics.median and statistics.quantiles(n=4), each truncated by int(). The wants were printed by Python 3.
func TestFirstRequestPercentilesAreTheStartingCostQuerys(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		values           []int64
		p25, median, p75 int64
	}{
		{[]int64{42}, 42, 42, 42},
		{[]int64{1, 2}, 0, 1, 2},
		{[]int64{10, 20, 30}, 10, 20, 30},
		{[]int64{5, 1, 9, 3}, 1, 4, 8},
		{[]int64{29506, 27000, 22700, 31000, 15000, 40000, 12000}, 15000, 27000, 31000},
	} {
		assert.Equal(t, []int64{c.p25, c.median, c.p75},
			[]int64{quartile(c.values, 1), median(c.values), quartile(c.values, 3)}, c.values)
	}
}
