package shim

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type syncBuf struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed bool
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuf) lines() []string {
	s := strings.TrimSuffix(b.String(), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func TestInputLineOnceDeduplicatesByKey(t *testing.T) {
	t.Parallel()

	var buf syncBuf
	in := &input{w: &buf}

	in.lineOnce("k1", []byte(`{"id":1}`))
	in.lineOnce("k1", []byte(`{"id":1}`))
	in.lineOnce("k2", []byte(`{"id":2}`))
	in.lineOnce("", []byte(`{"id":3}`))
	in.lineOnce("", []byte(`{"id":3}`))

	assert.Equal(t, "{\"id\":1}\n{\"id\":2}\n{\"id\":3}\n{\"id\":3}\n", buf.String())

	in.line([]byte(CloseLine))
	in.lineOnce("k3", []byte(`{"id":4}`))
	assert.Equal(t, "{\"id\":1}\n{\"id\":2}\n{\"id\":3}\n{\"id\":3}\n", buf.String())
}

func TestSendOnceDeduplicatesAcrossSocketConnections(t *testing.T) {
	t.Parallel()

	dir := shimTestDir(t)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, SocketFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	var buf syncBuf
	in := &input{w: &buf}
	stopping := make(chan string, 1)
	go accept(ln, in, stopping)

	require.NoError(t, SendOnce(t.Context(), dir, "late-ask:turn-1:s-1:1", []byte(`{"jsonrpc":"2.0","id":1000}`)))
	require.NoError(t, SendOnce(t.Context(), dir, "late-ask:turn-1:s-1:1", []byte(`{"jsonrpc":"2.0","id":1000}`)))
	require.NoError(t, SendOnce(t.Context(), dir, "late-ask:turn-1:s-1:2", []byte(`{"jsonrpc":"2.0","id":1001}`)))
	require.NoError(t, Send(t.Context(), dir, []byte(`{"jsonrpc":"2.0","id":1002}`)))

	require.Eventually(t, func() bool {
		return len(buf.lines()) == 3
	}, 5*time.Second, 10*time.Millisecond)
	assert.ElementsMatch(t, []string{
		`{"jsonrpc":"2.0","id":1000}`,
		`{"jsonrpc":"2.0","id":1001}`,
		`{"jsonrpc":"2.0","id":1002}`,
	}, buf.lines())
}

func TestSendPreservesFIFOOrder(t *testing.T) {
	t.Parallel()

	dir := shimTestDir(t)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, SocketFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	var buf syncBuf
	in := &input{w: &buf}
	stopping := make(chan string, 1)
	go accept(ln, in, stopping)

	const total = 20
	want := make([]string, 0, total)
	for i := range total {
		line := `{"seq":` + strconv.Itoa(i) + `}`
		want = append(want, line)
		require.NoError(t, Send(t.Context(), dir, []byte(line)))
	}

	// Each Send waits for the shim to write its lines before returning, so all lines are already in buf in exact order.
	assert.Equal(t, want, buf.lines())
}

// lostEOFListener hands accept connections whose half-close never reads as EOF, as Windows AF_UNIX sometimes does
// when shutdown(SD_SEND) races a pending read (golang/go#73140, golang/go#49352).
type lostEOFListener struct {
	net.Listener
	done <-chan struct{}
}

func (l lostEOFListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return lostEOFConn{Conn: c, done: l.done}, nil
}

type lostEOFConn struct {
	net.Conn
	done <-chan struct{}
}

func (c lostEOFConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if errors.Is(err, io.EOF) {
		<-c.done
	}
	return n, err
}

func TestSendDoesNotWaitForTheShimToSeeEOF(t *testing.T) {
	t.Parallel()

	dir := shimTestDir(t)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, SocketFile))
	require.NoError(t, err)
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = ln.Close()
	})

	var buf syncBuf
	go accept(lostEOFListener{Listener: ln, done: done}, &input{w: &buf}, make(chan string, 1))

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.NoError(t, Send(ctx, dir, []byte(`{"seq":0}`), []byte(`{"seq":1}`)))
	require.NoError(t, SendOnce(ctx, dir, "k", []byte(`{"seq":2}`)))
	require.NoError(t, SendOnce(ctx, dir, "k", []byte(`{"seq":2}`)))
	require.NoError(t, Send(ctx, dir, []byte(`{"seq":3}`)))

	assert.Equal(t, []string{`{"seq":0}`, `{"seq":1}`, `{"seq":2}`, `{"seq":3}`}, buf.lines())
}

// A shim started before acks closes the connection without writing anything. The stand-in closes once it has the
// line rather than at EOF, so the test does not wait on the half-close Windows may lose.
func TestSendTreatsAClosedConnectionAsDelivered(t *testing.T) {
	t.Parallel()

	dir := shimTestDir(t)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(dir, SocketFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	const line = "{\"seq\":0}\n"
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		raw := make([]byte, len(line))
		n, _ := io.ReadFull(c, raw)
		_ = c.Close()
		got <- string(raw[:n])
	}()

	require.NoError(t, Send(t.Context(), dir, []byte(`{"seq":0}`)))
	assert.Equal(t, line, <-got)
}
