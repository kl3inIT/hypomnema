package clientcli

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (issue #2518): the owner reads a week's tokens by billing class and first-request sizes in the terminal.
// One fresh implementer Dispatch on claude sent one request; one new chat of the Bot Ops sent one. A period the
// requests are not kept for is a usage error.
func TestTheOwnerReadsTokensByBillingClass(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	at := time.Now().Add(-time.Hour).UnixMilli()
	for _, q := range []string{
		`INSERT INTO bots (id, name, created_at, updated_at) VALUES ('bot_ops', 'Ops', 1000, 1000)`,
		fmt.Sprintf(`INSERT INTO chats (id, title, bot_id, created_at, updated_at)
			VALUES ('cht_new', 'New', 'bot_ops', %d, %d)`, at, at),
		`INSERT INTO runs (id, objective, status, created_by, repo, created_at, updated_at)
			VALUES ('run_a', 'Work', 'open', 'owner', 'acme/widgets', 1000, 1000)`,
		`INSERT INTO tasks (id, run_id, position, profile, spec, status, created_at, updated_at)
			VALUES ('tsk_i', 'run_a', 1, 'implementer', 'Build it', 'running', 1000, 1000)`,
		`INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status, created_at, updated_at)
			VALUES ('cnv_i', 'tsk_i', 'nod_1', '/wt/i', 'claude', 'claude', 'open', 1000, 1000)`,
		fmt.Sprintf(`INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, model, created_at, updated_at)
			VALUES ('dsp_i', 'tsk_i', 'cnv_i', 'nod_1', 'running', 'claude-subscription/claude-opus-5-5', %d, %d)`,
			at, at),
		`INSERT INTO gateway_keys (id, name, key_hash, models, dispatch_id, chat_id, bot_id, created_at) VALUES
			('gwk_i', 'dispatch-iiiiiiiiiiiiiiiiiiiiiiiiii', 'h_i', '["*"]', 'dsp_i', NULL, NULL, 1000),
			('gwk_c', 'chat-cccccccccccccccccccccccccc', 'h_c', '["*"]', NULL, 'cht_new', 'bot_ops', 1000)`,
		fmt.Sprintf(`INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts,
			outcome, status, prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens,
			cache_write_1h_tokens, duration_ms, cost_micros, source, created_at) VALUES
			('u1', 'gwk_i', 'claude-subscription/claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
				1, 1, 'ok', 200, 30000, 500, 10000, 19000, 4000, 9000, 1250000, 'gateway', %[1]d),
			('u2', 'gwk_c', 'claude-subscription/claude-sonnet-5-5', 'claude-subscription', 'claude-sonnet-5-5',
				1, 1, 'ok', 200, 15000, 100, 5000, 9000, 0, 4000, NULL, 'gateway', %[1]d)`, at),
	} {
		_, err := db.ExecContext(t.Context(), q)
		require.NoError(t, err)
	}

	g := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(context.Context, string) (modelgateway.ProviderInfo, error) {
			return modelgateway.ProviderInfo{}, modelgateway.ErrNotFound
		}, func(context.Context, string) (string, error) { return "", nil })
	w := newWorldWith(t, nil, func(srv *clientapi.Server) { srv.WithGatewayUsage(g) })
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "usage", "tokens")
	require.NoError(t, err)
	assert.Contains(t, out, "role\truntime\tmodel\trequests\tinput\tcache_write_5m\tcache_write_1h\tcache_read\toutput\t"+
		"cost_usd\tnotes\n"+
		"implementer\tclaude\tclaude-subscription/claude-opus-5-5\t1\t1000\t15000\t4000\t10000\t500\t1.25\t-\n")
	assert.Contains(t, out, "Ops\tclaude-subscription/claude-sonnet-5-5\t1\t1000\t9000\t0\t5000\t100\t0.00\t1 unpriced\n")
	assert.Contains(t, out, "implementer\tclaude\tclaude-subscription/claude-opus-5-5\t1\t0\t30000\t30000\t30000\t"+
		"10000\t19000\n")
	assert.Contains(t, out, "Ops\tclaude-subscription/claude-sonnet-5-5\t1\t0\t15000\t15000\t15000\t5000\t9000\n")

	_, err = w.cmd(t, "usage", "tokens", "--period", "90d")
	require.ErrorIs(t, err, ErrUsage)
}
