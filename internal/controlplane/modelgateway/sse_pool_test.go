package modelgateway

import (
	"bufio"
	"bytes"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSSEScannerBufPoolReuse(t *testing.T) {
	prev := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(prev) })

	bp1 := getSSEScannerBuf()
	require.Empty(t, *bp1)
	require.Equal(t, sseScannerBufSize, cap(*bp1))

	// Under -race, sync.Pool.Put intentionally drops ~25% of entries at random, so retry a few
	// times to verify pooling deterministically without flaking under the race detector.
	var reused bool
	for range 64 {
		*bp1 = append(*bp1, "stale-bytes"...)
		putSSEScannerBuf(bp1)

		bp2 := getSSEScannerBuf()
		require.Empty(t, *bp2)
		require.Equal(t, sseScannerBufSize, cap(*bp2))
		if bp2 == bp1 {
			reused = true
			putSSEScannerBuf(bp2)

			break
		}
		putSSEScannerBuf(bp2)
	}
	require.True(t, reused, "expected pooled buffer to be reused")
}

func TestSSEScannerBufPoolDropsOversizedAndUndersized(t *testing.T) {
	prev := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(prev) })

	putSSEScannerBuf(nil)

	big := make([]byte, 0, 256<<10)
	putSSEScannerBuf(&big)

	got := getSSEScannerBuf()
	require.Equal(t, sseScannerBufSize, cap(*got))
	putSSEScannerBuf(got)

	small := make([]byte, 0, 1024)
	putSSEScannerBuf(&small)

	got = getSSEScannerBuf()
	require.Equal(t, sseScannerBufSize, cap(*got))
	putSSEScannerBuf(got)
}

func BenchmarkSSEScannerBufPool(b *testing.B) {
	payload := []byte("data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	var r bytes.Reader

	b.ReportAllocs()
	for b.Loop() {
		r.Reset(payload)
		bp := getSSEScannerBuf()
		s := bufio.NewScanner(&r)
		s.Buffer(*bp, maxEventBytes)
		for s.Scan() {
		}
		putSSEScannerBuf(bp)
	}
}
