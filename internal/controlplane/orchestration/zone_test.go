package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestZoneNamed(t *testing.T) {
	t.Parallel()

	loc, err := ZoneNamed(" Asia/Ho_Chi_Minh ", nil)
	require.NoError(t, err)
	assert.Equal(t, "Asia/Ho_Chi_Minh", loc.String())

	loc, err = ZoneNamed("", nil)
	require.NoError(t, err)
	assert.Equal(t, time.UTC, loc)

	fallback := time.FixedZone("fallback", 3600)
	loc, err = ZoneNamed("  ", fallback)
	require.NoError(t, err)
	assert.Same(t, fallback, loc)

	for _, name := range []string{"Mars/Olympus", "../../etc/passwd", "/etc/localtime"} {
		_, err := ZoneNamed(name, nil)
		require.ErrorIs(t, err, ErrInvalid, name)
	}
}
