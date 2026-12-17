package orchestration

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// A Claude account Anthropic refused for good (issue #1763).

// tokenSet keeps a vault secret named for an account at a version, as the vault's tables hold it (the payload is never
// read here), and returns the token set as a refusal names it.
func tokenSet(t *testing.T, db *sql.DB, account string, version int) RefusedToken {
	t.Helper()

	ctx := t.Context()
	versionID := fmt.Sprintf("secv_%s_%d", account, version)

	if version == 1 {
		_, err := db.ExecContext(ctx, `INSERT INTO secrets (id, name, kind, current_version_id, created_at, updated_at)
			VALUES (?, ?, 'oauth_token_set', ?, 1, 1)`, "sec_"+account, account, versionID)
		require.NoError(t, err)
	}

	_, err := db.ExecContext(ctx, `INSERT INTO secret_versions (id, secret_id, version_number, payload_keys,
			encryption_scheme, key_id, encrypted_dek, encrypted_dek_nonce, nonce, ciphertext, created_at)
		VALUES (?, ?, ?, '[]', 'aes-256-gcm-envelope-v1', 'k1', zeroblob(48), zeroblob(12), zeroblob(12),
			zeroblob(17), 1)`, versionID, "sec_"+account, version)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE secrets SET current_version_id = ? WHERE id = ?`, versionID, "sec_"+account)
	require.NoError(t, err)

	return RefusedToken{Secret: account, Version: version}
}

// Scenario: Anthropic refused a Claude account for good two days and four hours after it was added, with words that
// hold a token. A refusal of a token set the owner has since signed in over records nothing. That one account goes
// off with why and when, and keeps when it was added; another account of the same organization keeps serving. No
// Inbox item is added (issue #2806). A second refusal an hour later changes nothing, the time first recorded
// included. Turning the account on clears why and when; a refusal after that is a new one.
func TestAClaudeAccountRefusedGoesOffAlone(t *testing.T) {
	t.Parallel()

	s, db, clock := newTestService(t)
	ctx := t.Context()

	login := func(email string) Account {
		t.Helper()

		a, err := s.SaveAccountLogin(ctx, AccountLogin{Runtime: "claude", ExternalID: "org-1", Email: email},
			func(id string) string { return "vault:" + id })
		require.NoError(t, err)

		return a
	}

	added := clock.Now()
	refused, sibling := login("a@example.com"), login("b@example.com")

	clock.now = added.Add(52 * time.Hour)
	at := clock.Now()

	stale := tokenSet(t, db, refused.ID, 1)
	current := tokenSet(t, db, refused.ID, 2)
	tokenSet(t, db, sibling.ID, 1)

	late, err := s.TakeAccountOff(ctx, "claude", refused.ID, stale, "authentication_error: OAuth token has been revoked")
	require.NoError(t, err)
	assert.Equal(t, AccountOff{}, late, "a refusal of a token set signed in over records nothing")

	off, err := s.TakeAccountOff(ctx, "claude", refused.ID, current,
		"authentication_error: OAuth access token has been revoked. Authorization: Bearer sk-ant-oat01-abcdef123456")
	require.NoError(t, err)
	assert.True(t, off.Taken)

	byID := func() map[string]Account {
		t.Helper()

		all, err := s.ListAccounts(ctx)
		require.NoError(t, err)

		out := map[string]Account{}
		for _, a := range all {
			out[a.ID] = a
		}

		return out
	}

	got := byID()[refused.ID]
	assert.Equal(t, AccountDisabled, got.Status)
	assert.Equal(t, OffAccountRefused, got.OffCode)
	assert.Equal(t, "authentication_error: OAuth access token has been revoked. Authorization: [removed]",
		got.OffReason)
	require.NotNil(t, got.OffAt)
	assert.Equal(t, at.UnixMilli(), got.OffAt.UnixMilli())
	assert.Equal(t, added.UnixMilli(), got.CreatedAt.UnixMilli(), "when it was added")

	other := byID()[sibling.ID]
	assert.Equal(t, AccountActive, other.Status, "another account of the same organization")
	assert.Empty(t, other.OffCode)
	assert.Nil(t, other.OffAt)

	notices, err := s.Inbox().List(ctx, inboxstore.Filter{SourceKind: inboxstore.FromAccount}, "", 50)
	require.NoError(t, err)
	assert.Empty(t, notices.Items, "a refused account adds no Inbox item")

	clock.now = at.Add(time.Hour)

	again, err := s.TakeAccountOff(ctx, "claude", refused.ID, current,
		"permission_error: This organization has been disabled.")
	require.NoError(t, err)
	assert.False(t, again.Taken)

	got = byID()[refused.ID]
	assert.Equal(t, at.UnixMilli(), got.OffAt.UnixMilli(), "a second refusal keeps the time first recorded")
	assert.Contains(t, got.OffReason, "OAuth access token has been revoked", "and why")

	require.NoError(t, s.EnableAccount(ctx, refused.ID))

	got = byID()[refused.ID]
	assert.Equal(t, AccountActive, got.Status)
	assert.Empty(t, got.OffCode)
	assert.Empty(t, got.OffReason)
	assert.Nil(t, got.OffAt)

	later, err := s.TakeAccountOff(ctx, "claude", refused.ID, current,
		"permission_error: This organization has been disabled.")
	require.NoError(t, err)
	assert.True(t, later.Taken)

	notices, err = s.Inbox().List(ctx, inboxstore.Filter{SourceKind: inboxstore.FromAccount}, "", 50)
	require.NoError(t, err)
	assert.Empty(t, notices.Items, "a refusal after the owner turned it on adds no Inbox item")

	_, err = s.TakeAccountOff(ctx, "codex", sibling.ID, RefusedToken{Secret: sibling.ID, Version: 1}, "refused")
	require.ErrorIs(t, err, ErrInvalid, "the runtime named is the account's")
}

// Scenario: the migration goes down with an account refused for good, another off for its workspace and one in use:
// the refused account stays off, without why or when, since the schema before has no code for it; the others stay
// as they were. Up again, an account can be refused again; a code nobody knows is still refused.
func TestTheAccountRefusedMigrationGoesDownAndUp(t *testing.T) {
	t.Parallel()

	s, db, _ := newTestService(t)
	ctx := t.Context()

	login := func(runtime, external, email string) Account {
		t.Helper()

		a, err := s.SaveAccountLogin(ctx, AccountLogin{Runtime: runtime, ExternalID: external, Email: email},
			func(id string) string { return "vault:" + id })
		require.NoError(t, err)

		return a
	}

	refused, workspace, serving := login("claude", "org-1", "a@example.com"), login("codex", "ws-1", "b@example.com"),
		login("claude", "org-2", "c@example.com")

	_, err := s.TakeAccountOff(ctx, "claude", refused.ID, tokenSet(t, db, refused.ID, 1),
		"permission_error: This organization has been disabled.")
	require.NoError(t, err)
	_, err = s.TakeWorkspaceOff(ctx, "codex", workspace.ID, "deactivated_workspace")
	require.NoError(t, err)

	p, err := provider(db)
	require.NoError(t, err)

	_, err = p.DownTo(ctx, migrationBefore(t, "_claude_account_refused.sql"))
	require.NoError(t, err)

	type row struct {
		status            string
		code, reason, at  any
		created, position int64
	}

	read := func(id string) row {
		t.Helper()

		var r row
		require.NoError(t, db.QueryRowContext(ctx,
			`SELECT status, off_code, off_reason, off_at, created_at, position FROM accounts WHERE id = ?`, id).
			Scan(&r.status, &r.code, &r.reason, &r.at, &r.created, &r.position))

		return r
	}

	down := read(refused.ID)
	assert.Equal(t, "disabled", down.status, "it stays off")
	assert.Nil(t, down.code)
	assert.Nil(t, down.reason)
	assert.Nil(t, down.at)
	assert.NotZero(t, down.created)

	kept := read(workspace.ID)
	assert.Equal(t, "workspace_deactivated", kept.code)
	assert.NotNil(t, kept.at)
	assert.Equal(t, "active", read(serving.ID).status)

	_, err = db.ExecContext(ctx, `UPDATE accounts SET off_code = 'account_refused' WHERE id = ?`, serving.ID)
	require.Error(t, err, "the schema before knows no account_refused")

	require.NoError(t, Migrate(ctx, db), "and up again")

	assert.Equal(t, "workspace_deactivated", read(workspace.ID).code)

	_, err = s.TakeAccountOff(ctx, "claude", serving.ID, tokenSet(t, db, serving.ID, 1),
		"permission_error: This organization has been disabled.")
	require.NoError(t, err)
	assert.Equal(t, OffAccountRefused, read(serving.ID).code)

	_, err = db.ExecContext(ctx, `UPDATE accounts SET off_code = 'nope' WHERE id = ?`, refused.ID)
	require.Error(t, err, "a code nobody knows")
}

// Scenario (issues #2433, #2813): a gateway-backed Dispatch settling with CoolingAuth does not cool or turn off the
// synthetic "gateway" account (or any real account) and holds the pinned Task via NotBefore rather than treating
// "gateway" as a refused worker account.
func TestGatewayDispatchAuthCoolingDoesNotRefuseOrCoolGateway(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	ctx := t.Context()

	created := w.tasks(NewTask{Ref: "gw-auth", Kind: "narrow", Runtime: "codex", Spec: "work"})[0]
	out := w.schedule().Created
	require.Len(t, out, 1)
	d := w.dispatchOf(out[0])
	require.Equal(t, profilestore.GatewayAccountRef, w.conversation(d.ConversationID).AccountRef)

	call := w.begin(d.ID)
	require.NoError(t, w.finish(call, Outcome{
		Class:  FailureRateLimited,
		Result: Result{CoolingCode: CoolingAuth, Summary: "auth refused"},
	}))

	task := w.task(created.ID)
	assert.Equal(t, TaskReady, task.Status)
	require.NotNil(t, task.NotBefore, "a gateway auth failure holds the pinned Task instead of marking gateway refused")
	assert.Equal(t, t0.Add(RateLimitCooldown), *task.NotBefore)

	_, cooling, err := w.s.AccountCooldown(ctx, "codex", profilestore.GatewayAccountRef)
	require.NoError(t, err)
	assert.False(t, cooling, "the gateway cools its own accounts, not the synthetic gateway ref")

	accounts, err := w.s.ListAccounts(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, accounts)
	for _, a := range accounts {
		assert.Equal(t, AccountActive, a.Status, "account %s stays active", a.ID)
	}
}

// Scenario (issue #2806): open "Account refused" Inbox items created before this change are closed as done once by
// the migration (including snoozed ones), while already-closed refused-account items, deactivated-workspace notices,
// and unrelated open items stay untouched.
func TestTheMigrationClosesOpenRefusedAccountInboxItems(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := databaseAt(t, migrationBefore(t, "_close_refused_account_inbox_items.sql"))

	for _, row := range [][]any{
		// id, state, snoozed_until, title, source_kind, source_id, created_by_kind, created_by, idempotency_key, idempotency_hash, closed_at
		{
			"tdo_refused_open", "open", nil,
			"Account refused: claude account a@example.com is off",
			"account", "claude:acc_1", "system", "accounts",
			"hypomnema:account:claude:acc_1:1000", "account", nil,
		},
		{
			"tdo_refused_snoozed", "open", int64(9999999999999),
			"Account refused: antigravity account b@example.com is off",
			"account", "antigravity:acc_2", "system", "accounts",
			"hypomnema:account:antigravity:acc_2:2000", "account", nil,
		},
		{
			"tdo_refused_closed", "dropped", nil,
			"Account refused: claude account c@example.com is off",
			"account", "claude:acc_3", "system", "accounts",
			"hypomnema:account:claude:acc_3:3000", "account", int64(3500),
		},
		{
			"tdo_workspace_off", "open", nil,
			"Workspace deactivated by OpenAI: Codex account d@example.com is off",
			"account", "codex:ws_1", "system", "accounts",
			"hypomnema:account:codex:ws_1:4000", "account", nil,
		},
		{
			"tdo_unrelated", "open", nil,
			"Account refused: follow up with support",
			"owner", "", "owner", "",
			nil, nil, nil,
		},
	} {
		_, err := db.ExecContext(ctx, `INSERT INTO todos (
				id, state, snoozed_until, title, source_kind, source_id,
				created_by_kind, created_by, assignee_kind, assignee,
				idempotency_key, idempotency_hash, closed_at, created_at, updated_at
			) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, 'me', '', ?9, ?10, ?11, 1, 1)`, row...)
		require.NoError(t, err, row)
	}

	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, CheckSchema(ctx, db))

	s := New(db, &fakeClock{now: t0}, func(prefix string) string { return prefix + "_new" })

	for _, id := range []string{"tdo_refused_open", "tdo_refused_snoozed"} {
		got, err := s.Inbox().Get(ctx, id)
		require.NoError(t, err, id)
		assert.Equal(t, inboxstore.Done, got.State, id)
		assert.Nil(t, got.SnoozedUntil, id)
		assert.NotNil(t, got.ClosedAt, id)
		assert.Equal(t, 2, got.Revision, id)
		require.Len(t, got.Events, 1, id)
		assert.Equal(t, inboxstore.Actor{Kind: inboxstore.System, ID: "accounts"}, got.Events[0].Actor, id)
		assert.Equal(t, inboxstore.EventState, got.Events[0].Kind, id)
		assert.Equal(t, 2, got.Events[0].Revision, id)
		assert.JSONEq(t, `{"state":"open"}`, string(got.Events[0].Before), id)
		assert.JSONEq(t, `{"state":"done","reason":"Refused accounts are shown on the Models page without an Inbox item."}`,
			string(got.Events[0].After), id)
	}

	closed, err := s.Inbox().Get(ctx, "tdo_refused_closed")
	require.NoError(t, err)
	assert.Equal(t, inboxstore.Dropped, closed.State, "an already-closed refused-account item stays as it was")
	assert.Equal(t, 1, closed.Revision)
	assert.Empty(t, closed.Events)

	for _, id := range []string{"tdo_workspace_off", "tdo_unrelated"} {
		kept, err := s.Inbox().Get(ctx, id)
		require.NoError(t, err, id)
		assert.Equal(t, inboxstore.Open, kept.State, id)
		assert.Equal(t, 1, kept.Revision, id)
		assert.Empty(t, kept.Events, id)
	}
}

// Scenario (issue #2813): any non-closed "Account refused" Inbox item left after 00303 (in open, doing, review, or
// proposed, including items with a work attempt or approval_id) is closed as done by the follow-up migration with its
// work/approval fields cleared, while already-closed refused-account items, deactivated-workspace notices, and
// unrelated items stay untouched.
func TestTheMigrationClosesRemainingRefusedAccountInboxItems(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := databaseAt(t, migrationBefore(t, "_close_remaining_refused_account_inbox_items.sql"))

	type seed struct {
		id, state, title, sourceKind, sourceID, createdByKind, createdBy, assigneeKind, assignee string
		snoozedUntil, workStartedAt, closedAt                                                    any
		workAttempt, workKind, workID, workBot, approvalID, idempotencyKey, idempotencyHash      any
	}

	for _, r := range []seed{
		{
			id: "tdo_refused_open", state: "open", snoozedUntil: int64(9999999999999),
			title:      "Account refused: claude account a@example.com is off",
			sourceKind: "account", sourceID: "claude:acc_1", createdByKind: "system", createdBy: "accounts",
			assigneeKind: "me", idempotencyKey: "hypomnema:account:claude:acc_1:1000", idempotencyHash: "account",
		},
		{
			id: "tdo_refused_doing", state: "doing",
			title:      "Account refused: claude account b@example.com is off",
			sourceKind: "account", sourceID: "claude:acc_2", createdByKind: "system", createdBy: "accounts",
			assigneeKind: "bot", assignee: "bot_1",
			workAttempt: "att_1", workKind: "chat", workID: "cht_1", workBot: "bot_1", workStartedAt: int64(1000),
			idempotencyKey: "hypomnema:account:claude:acc_2:2000", idempotencyHash: "account",
		},
		{
			id: "tdo_refused_review", state: "review",
			title:      "Account refused: antigravity account c@example.com is off",
			sourceKind: "account", sourceID: "antigravity:acc_3", createdByKind: "system", createdBy: "accounts",
			assigneeKind: "bot", assignee: "bot_1",
			workAttempt: "att_2", workKind: "run", workID: "run_1", workBot: "bot_1", workStartedAt: int64(2000),
			approvalID: "apr_1", idempotencyKey: "hypomnema:account:antigravity:acc_3:3000", idempotencyHash: "account",
		},
		{
			id: "tdo_refused_proposed", state: "proposed",
			title:      "Account refused: claude account d@example.com is off",
			sourceKind: "account", sourceID: "claude:acc_4", createdByKind: "system", createdBy: "accounts",
			assigneeKind: "me", idempotencyKey: "hypomnema:account:claude:acc_4:4000", idempotencyHash: "account",
		},
		{
			id: "tdo_refused_closed", state: "dropped", closedAt: int64(3500),
			title:      "Account refused: claude account e@example.com is off",
			sourceKind: "account", sourceID: "claude:acc_5", createdByKind: "system", createdBy: "accounts",
			assigneeKind: "me", idempotencyKey: "hypomnema:account:claude:acc_5:5000", idempotencyHash: "account",
		},
		{
			id: "tdo_workspace_off_doing", state: "doing",
			title:      "Workspace deactivated by OpenAI: Codex account f@example.com is off",
			sourceKind: "account", sourceID: "codex:ws_1", createdByKind: "system", createdBy: "accounts",
			assigneeKind: "bot", assignee: "bot_1",
			workAttempt: "att_3", workKind: "chat", workID: "cht_2", workBot: "bot_1", workStartedAt: int64(3000),
			idempotencyKey: "hypomnema:account:codex:ws_1:6000", idempotencyHash: "account",
		},
		{
			id: "tdo_unrelated_review", state: "review",
			title:      "Account refused: follow up with support",
			sourceKind: "owner", sourceID: "", createdByKind: "owner", createdBy: "",
			assigneeKind: "bot", assignee: "bot_1",
			workAttempt: "att_4", workKind: "run", workID: "run_2", workBot: "bot_1", workStartedAt: int64(4000),
			approvalID: "apr_2",
		},
	} {
		_, err := db.ExecContext(ctx, `INSERT INTO todos (
				id, state, snoozed_until, title, source_kind, source_id,
				created_by_kind, created_by, assignee_kind, assignee,
				work_attempt, work_kind, work_id, work_bot, work_started_at, approval_id,
				idempotency_key, idempotency_hash, closed_at, created_at, updated_at
			) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15, ?16, ?17, ?18, ?19, 1, 1)`,
			r.id, r.state, r.snoozedUntil, r.title, r.sourceKind, r.sourceID,
			r.createdByKind, r.createdBy, r.assigneeKind, r.assignee,
			r.workAttempt, r.workKind, r.workID, r.workBot, r.workStartedAt, r.approvalID,
			r.idempotencyKey, r.idempotencyHash, r.closedAt)
		require.NoError(t, err, r.id)
	}

	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, CheckSchema(ctx, db))

	s := New(db, &fakeClock{now: t0}, func(prefix string) string { return prefix + "_new" })

	for _, tc := range []struct {
		id, prevState string
	}{
		{"tdo_refused_open", "open"},
		{"tdo_refused_doing", "doing"},
		{"tdo_refused_review", "review"},
		{"tdo_refused_proposed", "proposed"},
	} {
		got, err := s.Inbox().Get(ctx, tc.id)
		require.NoError(t, err, tc.id)
		assert.Equal(t, inboxstore.Done, got.State, tc.id)
		assert.Nil(t, got.SnoozedUntil, tc.id)
		assert.Nil(t, got.Work, tc.id)
		assert.Empty(t, got.ApprovalID, tc.id)
		assert.NotNil(t, got.ClosedAt, tc.id)
		assert.Equal(t, 2, got.Revision, tc.id)
		require.Len(t, got.Events, 1, tc.id)
		assert.Equal(t, inboxstore.Actor{Kind: inboxstore.System, ID: "accounts"}, got.Events[0].Actor, tc.id)
		assert.Equal(t, inboxstore.EventState, got.Events[0].Kind, tc.id)
		assert.Equal(t, 2, got.Events[0].Revision, tc.id)
		assert.JSONEq(t, fmt.Sprintf(`{"state":%q}`, tc.prevState), string(got.Events[0].Before), tc.id)
		assert.JSONEq(t, `{"state":"done","reason":"Refused accounts are shown on the Models page without an Inbox item."}`,
			string(got.Events[0].After), tc.id)
	}

	closed, err := s.Inbox().Get(ctx, "tdo_refused_closed")
	require.NoError(t, err)
	assert.Equal(t, inboxstore.Dropped, closed.State)
	assert.Equal(t, 1, closed.Revision)
	assert.Empty(t, closed.Events)

	wsOff, err := s.Inbox().Get(ctx, "tdo_workspace_off_doing")
	require.NoError(t, err)
	assert.Equal(t, inboxstore.Doing, wsOff.State)
	require.NotNil(t, wsOff.Work)
	assert.Equal(t, "att_3", wsOff.Work.Attempt)
	assert.Equal(t, 1, wsOff.Revision)
	assert.Empty(t, wsOff.Events)

	unrelated, err := s.Inbox().Get(ctx, "tdo_unrelated_review")
	require.NoError(t, err)
	assert.Equal(t, inboxstore.Review, unrelated.State)
	require.NotNil(t, unrelated.Work)
	assert.Equal(t, "att_4", unrelated.Work.Attempt)
	assert.Equal(t, "apr_2", unrelated.ApprovalID)
	assert.Equal(t, 1, unrelated.Revision)
	assert.Empty(t, unrelated.Events)
}
