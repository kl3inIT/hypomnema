package controlplane

// Scratch for issue #1512 Part 1.3 (never for main): the queries of the owner's pages at two sizes. Run with
// HYP_QUERY_LOG=<file> PAGES1512=1.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func TestPages1512(t *testing.T) {
	if os.Getenv("PAGES1512") == "" {
		t.Skip("PAGES1512=1")
	}
	for _, n := range []int{1, 5, 50} {
		t.Run(fmt.Sprint(n), func(t *testing.T) { pages1512(t, n) })
	}
}

func pages1512(t *testing.T, n int) {
	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	var chatID string
	for i := range n {
		c, err := svc.CreateChat(ctx, "", fmt.Sprintf("chat %d", i))
		require.NoError(t, err)
		chatID = c.ID
		for j := range 10 {
			_, err := svc.AddChatMessage(ctx, c.ID, orchestration.ChatOwner, fmt.Sprintf("m%d", j))
			require.NoError(t, err)
		}
		run, err := svc.CreateRun(ctx, orchestration.NewRun{Objective: "o", CreatedBy: "owner", ChatID: c.ID})
		require.NoError(t, err)
		_, err = svc.CreateTasks(ctx, run.ID, []orchestration.NewTask{{Ref: "a", Spec: "a"}, {Ref: "b", Spec: "b"},
			{Ref: "c", Spec: "c"}})
		require.NoError(t, err)
		_, err = svc.Inbox().Create(ctx, inboxstore.Actor{Kind: "owner", ID: "owner"},
			inboxstore.NewTodo{Title: fmt.Sprintf("todo %d", i), State: inboxstore.Open, Source: inboxstore.Source{Kind: inboxstore.ByHand}, Assignee: inboxstore.Assignee{Kind: inboxstore.Me}})
		require.NoError(t, err)
	}

	reqCtx := context.WithValue(ctx, http.ServerContextKey, &http.Server{})
	for _, tick := range []struct {
		name string
		fn   func() error
	}{
		{"Schedule", func() error { _, err := svc.Schedule(reqCtx); return err }},
		{"Reap", func() error { _, err := svc.Reap(reqCtx); return err }},
		{"WakeChats", func() error { _, err := svc.WakeChats(reqCtx); return err }},
	} {
		var durs []time.Duration
		var counts map[string]int
		for range 7 {
			sqlite.ScratchTake()
			begin := time.Now()
			require.NoError(t, tick.fn())
			durs = append(durs, time.Since(begin))
			counts, _ = sqlite.ScratchTake()
		}
		total := 0
		var names []string
		for k, v := range counts {
			total += v
			if v > 1 {
				names = append(names, fmt.Sprintf("%s×%d", k, v))
			}
		}
		slices.Sort(names)
		slices.Sort(durs)
		t.Logf("PAGES1512 n=%d tick %s: queries=%d median=%v max=%v repeated: %s", n, tick.name, total,
			durs[3].Round(time.Microsecond), durs[6].Round(time.Microsecond), strings.Join(names, " "))
	}

	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	mux := http.NewServeMux()
	require.NoError(t, clientapi.New(svc, slog.New(slog.DiscardHandler), stop).Register(mux))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, owner, err := svc.AddToken(ctx, "owner", bearertoken.Owner)
	require.NoError(t, err)

	for _, path := range []string{"/chats", "/chats/" + chatID, "/chats/" + chatID + "/messages", "/runs", "/tasks",
		"/inbox", "/nodes", "/questions", "/bots"} {
		var durs []time.Duration
		total, code := 0, 0
		var counts map[string]int
		for range 7 {
			sqlite.ScratchTake()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1"+path, nil)
			req.Header.Set("Authorization", "Bearer "+owner)
			begin := time.Now()
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			durs = append(durs, time.Since(begin))
			code = resp.StatusCode
			counts, _ = sqlite.ScratchTake()
		}
		total = 0
		var names []string
		for k, v := range counts {
			total += v
			if v > 1 {
				names = append(names, fmt.Sprintf("%s×%d", k, v))
			}
		}
		slices.Sort(names)
		slices.Sort(durs)
		p := strings.ReplaceAll(path, chatID, "{id}")
		t.Logf("PAGES1512 n=%d GET %s: status=%d queries=%d median=%v max=%v repeated: %s", n, p, code, total,
			durs[3].Round(time.Microsecond), durs[6].Round(time.Microsecond), strings.Join(names, " "))
	}
}
