package bridge

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRetryTransient(t *testing.T) {
	t.Parallel()

	errTransient := errors.New("sharing violation")
	isTransient := func(err error) bool { return errors.Is(err, errTransient) }

	t.Run("succeeds after transient failures", func(t *testing.T) {
		t.Parallel()

		attempts := 0
		err := retryTransient(func() error {
			attempts++
			if attempts < 3 {
				return errTransient
			}

			return nil
		}, isTransient)

		require.NoError(t, err)
		assert.Equal(t, 3, attempts)
	})

	t.Run("does not retry non-transient error", func(t *testing.T) {
		t.Parallel()

		attempts := 0
		err := retryTransient(func() error {
			attempts++

			return os.ErrNotExist
		}, isTransient)

		require.ErrorIs(t, err, os.ErrNotExist)
		assert.Equal(t, 1, attempts)
	})

	t.Run("returns last error when retries exhaust", func(t *testing.T) {
		t.Parallel()

		attempts := 0
		err := retryTransient(func() error {
			attempts++

			return errTransient
		}, isTransient)

		require.ErrorIs(t, err, errTransient)
		assert.Equal(t, len(transientRetryDelays)+1, attempts)
	})
}
