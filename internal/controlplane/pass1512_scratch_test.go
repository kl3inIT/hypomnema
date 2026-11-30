package controlplane

// Scratch for issue #1512 Part 1 (never for main): what the coordinator's pass costs on every commit, and the hot
// queries' times on modernc, at zm's sizes. Run with HYP_QUERY_LOG=<file> PASS1512=1.

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func rchar(t *testing.T) int64 {
	b, err := os.ReadFile("/proc/self/io")
	require.NoError(t, err)
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "rchar: "); ok {
			n, _ := strconv.ParseInt(v, 10, 64)
			return n
		}
	}
	return 0
}

func TestPass1512(t *testing.T) {
	if os.Getenv("PASS1512") == "" {
		t.Skip("PASS1512=1")
	}
	for _, chatsWithRuns := range []int{22, 200} {
		t.Run(strconv.Itoa(chatsWithRuns), func(t *testing.T) { pass1512(t, chatsWithRuns) })
	}
}

func pass1512(t *testing.T, chatsWithRuns int) {
	ctx := t.Context()
	path := sqlitetest.Migrated(t, orchestration.Migrate)
	db, err := sqlite.Open(ctx, sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	n1512Seed(t, db, n1512Size{usage: 131334, dispatchN: 3270, cooling: true})

	now := time.Now().UnixMilli()
	blob := 1500
	if v := os.Getenv("PASS1512_BLOB"); v != "" {
		blob, _ = strconv.Atoi(v)
	}
	seed := []string{
		"PRAGMA foreign_keys=OFF",
		fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 477)
INSERT INTO chats (id, title, created_at, updated_at) SELECT printf('cht_%%04d', i), 'chat', %d, %d FROM n`, now, now),
		fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 413)
INSERT INTO runs (id, objective, status, created_by, created_at, updated_at, chat_id)
SELECT printf('run_%%04d', i), 'x', CASE WHEN i %% 20 = 0 THEN 'open' ELSE 'finished' END, 'c', %d, %d,
  printf('cht_%%04d', 1 + i %% %d) FROM n`, now, now, chatsWithRuns),
		// 57 events a run; the last of each run's task.status ends.
		fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 23811)
INSERT INTO events (kind, run_id, task_id, payload, created_at)
SELECT CASE WHEN i %% 57 = 0 THEN 'run.finished' WHEN i %% 3 = 0 THEN 'task.status' ELSE 'dispatch.status' END,
  printf('run_%%04d', 1 + i %% 413), printf('tsk_%%06d', i %% 1233),
  CASE WHEN i %% 3 = 0 THEN '{"to":"' || CASE WHEN i %% 9 = 0 THEN 'succeeded' ELSE 'running' END || '"}' ELSE '{}' END,
  %d - (23811 - i) * 30000 FROM n`, now),
		// chat_messages: a spread of sizes, as a Bot's tool calls carry their results in parts (assumed: tool 4 KB,
		// coordinator 2 KB, owner and system 200 B). Every one delivered or never to be, as on a quiet server.
		fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 31102)
INSERT INTO chat_messages (chat_id, role, text, parts, delivered_at, created_at)
SELECT printf('cht_%%04d', 1 + i %% 477),
  CASE i %% 4 WHEN 0 THEN 'owner' WHEN 1 THEN 'coordinator' WHEN 2 THEN 'tool' ELSE 'system' END,
  substr(hex(randomblob(100)), 1, 200),
  CASE i %% 4 WHEN 1 THEN json_array(hex(randomblob(%d))) WHEN 2 THEN json_array(hex(randomblob(%d))) END,
  CASE WHEN i %% 4 IN (0, 3) THEN %d END, %d - (31102 - i) * 20000 FROM n`, blob, blob, now, now),
		"PRAGMA foreign_keys=ON",
	}
	for _, q := range seed {
		_, err := db.ExecContext(ctx, q)
		require.NoError(t, err, q)
	}
	// The wake-ups already written: a pass on a quiet server adds none.
	_, err = svc.WakeChats(ctx)
	require.NoError(t, err)

	var size int64
	require.NoError(t, db.QueryRowContext(ctx,
		"SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()").Scan(&size))

	reqCtx := context.WithValue(ctx, http.ServerContextKey, &http.Server{})
	measure := func(name string, fn func(ctx context.Context) error) {
		var durs []time.Duration
		var bytes []int64
		var queries int
		for range 9 {
			sqlite.ScratchTake()
			r0, begin := rchar(t), time.Now()
			require.NoError(t, fn(reqCtx), name)
			durs = append(durs, time.Since(begin))
			bytes = append(bytes, rchar(t)-r0)
			counts, _ := sqlite.ScratchTake()
			queries = 0
			for _, n := range counts {
				queries += n
			}
		}
		slices.Sort(durs)
		slices.Sort(bytes)
		t.Logf("PASS1512 blob=%d chatsWithRuns=%d db=%dMB | %s: queries=%d median=%v max=%v read=%dKB(median)",
			blob, chatsWithRuns, size>>20, name, queries, durs[4].Round(time.Microsecond), durs[8].Round(time.Microsecond),
			bytes[4]>>10)
	}
	raw := func(q string, args ...any) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			rows, err := db.QueryContext(ctx, q, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
			}
			_ = rows.Close()
			return rows.Err()
		}
	}

	// The coordinator's pass reads (coordinator.go pass): WakeChats, ChatsWithUndelivered, ChatsWithQueue.
	measure("pass: WakeChats", func(ctx context.Context) error { _, err := svc.WakeChats(ctx); return err })
	measure("pass: ChatsWithUndelivered", func(ctx context.Context) error { _, err := svc.ChatsWithUndelivered(ctx); return err })
	measure("pass: ChatsWithQueue", func(ctx context.Context) error { _, err := svc.ChatsWithQueue(ctx); return err })
	measure("ListAccounts (loadPlacement, wait stored)", func(ctx context.Context) error { _, err := svc.ListAccounts(ctx); return err })

	measure("q ListAnsweredGatewayModels (v0.9.151)", raw(`SELECT d.model, CAST(max(u.created_at) AS INTEGER)
FROM dispatches d CROSS JOIN gateway_keys k ON k.dispatch_id = d.id CROSS JOIN gateway_usage u ON u.key_id = k.id
WHERE d.created_at >= ? AND u.outcome = 'ok' AND d.model IS NOT NULL GROUP BY d.model`, now-3600000))
	measure("q ListAnsweredGatewayModels (v0.9.150)", raw(`SELECT d.model, CAST(max(u.created_at) AS INTEGER)
FROM dispatches d JOIN gateway_keys k ON k.dispatch_id = d.id JOIN gateway_usage u ON u.key_id = k.id
WHERE d.created_at >= ? AND u.outcome = 'ok' AND d.model IS NOT NULL GROUP BY d.model`, now-3600000))
	measure("q GatewayKeysLastUsed", raw(`SELECT key_id, CAST(MAX(created_at) AS INTEGER) FROM gateway_usage GROUP BY key_id`))
	measure("q CountRepliesOfBotSince", raw(`SELECT count(*) FROM chat_messages m JOIN chats c ON c.id = m.chat_id
WHERE c.bot_id = ? AND m.role = 'coordinator' AND m.created_at >= ? AND m.chat_id <> ?`, "coordinator", now-86400000, "x"))
	measure("q ListGatewayUsage page", raw(`SELECT * FROM gateway_usage ORDER BY created_at DESC, id DESC LIMIT 50`))
	_ = sql.ErrNoRows
}
