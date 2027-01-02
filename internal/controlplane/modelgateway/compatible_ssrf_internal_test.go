package modelgateway

import (
	"context"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2115): compatible-provider DialContext rejects cloud metadata, link-local, and (by default)
// private/loopback IPs at dial time — including when a hostname resolves to a blocked IP (DNS rebinding) or mixes
// a public IP with a blocked IP.
func TestCompatibleDialContextBlocksDNSRebindingAndMetadata(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	t.Run("hostname resolving to cloud metadata is blocked even when private providers are allowed", func(t *testing.T) {
		t.Parallel()

		dial := newCompatibleDialContext(nil, func() bool { return true },
			func(_ context.Context, _ string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			})

		conn, err := dial(ctx, "tcp", "rebind.example:80")
		require.Error(t, err)
		assert.Nil(t, conn)
		assert.Contains(t, err.Error(), "metadata")
	})

	t.Run("hostname resolving to loopback is blocked when private providers are disallowed", func(t *testing.T) {
		t.Parallel()

		dial := newCompatibleDialContext(nil, func() bool { return false },
			func(_ context.Context, _ string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			})

		conn, err := dial(ctx, "tcp", "rebind.example:80")
		require.Error(t, err)
		assert.Nil(t, conn)
		assert.Contains(t, err.Error(), "private or loopback")
	})

	t.Run("dual-record hostname mixing public and blocked IP is rejected before dialing", func(t *testing.T) {
		t.Parallel()

		dial := newCompatibleDialContext(nil, func() bool { return false },
			func(_ context.Context, _ string) ([]netip.Addr, error) {
				return []netip.Addr{
					netip.MustParseAddr("93.184.216.34"),
					netip.MustParseAddr("10.0.0.5"),
				}, nil
			})

		conn, err := dial(ctx, "tcp", "dual.example:443")
		require.Error(t, err)
		assert.Nil(t, conn)
		assert.Contains(t, err.Error(), "private or loopback")
	})

	t.Run("direct metadata IP literal is blocked even when private providers are allowed", func(t *testing.T) {
		t.Parallel()

		dial := newCompatibleDialContext(nil, func() bool { return true }, nil)

		conn, err := dial(ctx, "tcp", "169.254.169.254:80")
		require.Error(t, err)
		assert.Nil(t, conn)
		assert.Contains(t, err.Error(), "metadata")
	})
}
