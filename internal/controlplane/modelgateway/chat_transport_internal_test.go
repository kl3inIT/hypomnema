package modelgateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deadConn is a connection that is got and takes nothing.
type deadConn struct{ net.Conn }

func (deadConn) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// Scenario (issue #3006): a provider is told to be given a request once it was written there, not when a connection to
// it is held: one that breaks before a word is written was given nothing. One that answers is given it once.
func TestAProviderIsGivenARequestOnceItIsWritten(t *testing.T) {
	t.Parallel()

	// Longer than the transport's buffer, as a picture is: a shorter request is told written before it is flushed.
	picture := strings.Repeat("the picture ", 1000)
	given := 0
	ctx := WithGiven(t.Context(), func() { given++ })
	ask := func(client *http.Client, url string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(picture))
		require.NoError(t, err)

		resp, err := doChatHTTP(client, req)
		if err == nil {
			require.NoError(t, resp.Body.Close())
		}

		return err
	}

	broken := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		near, far := net.Pipe()
		t.Cleanup(func() { _, _ = near.Close(), far.Close() })

		return deadConn{near}, nil
	}}
	t.Cleanup(broken.CloseIdleConnections)

	require.Error(t, ask(&http.Client{Transport: broken}, "http://provider.test"))
	assert.Zero(t, given)

	answering := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	t.Cleanup(answering.Close)

	require.NoError(t, ask(answering.Client(), answering.URL))
	assert.Equal(t, 1, given)
}
