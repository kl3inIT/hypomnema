package orchestration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The push of blocked work (issue #3023): a Bot or a worker is stuck, or a finished pull request waits, and nobody
// looks. Coder pushes a chat that ends in an error with the error as its words, and not its subagents'
// (coderd/x/chatd/chatd.go:2038-2063 at 26f01ba); OpenClaw switches each category on its own and drops a push that is
// no longer current (src/infra/push-web-preferences.ts, src/gateway/event-web-push.ts at 60ea083). Neither waits,
// groups, or keeps what it told of: that part is the owner's rule (2026-12-27, #3023).
//
// Every TellBlockedEvery the watcher works out what is blocked now from times the store already keeps and compares it
// with push_blocks, what was told of, so that nothing is held in memory over a restart. It reads on the read pool and
// writes only when something is to be told or has ended. Only how long a Task has waited for one reason is kept
// nowhere else, so the scheduler notes it as it finds it (waitBlocks).

// The causes of a block (push_blocks.cause).
const (
	blockedTurn        = "turn"
	blockedWait        = "wait"
	blockedStalled     = "stalled"
	blockedReviewLimit = "review_limit"
	blockedFinished    = "finished"
)

// neverTold is told_at of a block the owner is not told of: older than the watcher, or come while the switch was off.
const neverTold = 0

// ChatCompactFailedPrefix starts the failed row of a compaction the owner asked for: he sees it, and the chat is not
// blocked.
const ChatCompactFailedPrefix = "Context compaction failed: "

// BlockedPush reports whether the owner is told of blocked work.
func (s *Service) BlockedPush(ctx context.Context) (bool, error) {
	set, err := s.read().PushSettings(ctx)
	if err != nil {
		return false, fmt.Errorf("reading the push settings: %w", err)
	}

	return set.Blocked == 1, nil
}

// SetBlockedPush turns the push of blocked work on or off.
func (s *Service) SetBlockedPush(ctx context.Context, on bool) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		var blocked int64
		if on {
			blocked = 1
		}

		if err := q.SetPushBlocked(ctx, blocked); err != nil {
			return fmt.Errorf("keeping the push settings: %w", err)
		}

		return nil
	})
}

// TellBlockedLoop runs TellBlocked every TellBlockedEvery until ctx ends. A pass that fails is logged, and the next
// one tries again.
func (s *Service) TellBlockedLoop(ctx context.Context, logger *slog.Logger) {
	tick := time.NewTicker(TellBlockedEvery)
	defer tick.Stop()

	for {
		if err := loopErr(ctx, s.TellBlocked(ctx)); err != nil {
			logger.WarnContext(ctx, "looking for blocked work failed",
				slog.String("event", "orchestration.tell_blocked_failed"), slog.String("error", err.Error()))
		}

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// TellBlocked makes one pass: it queues the push of what has been blocked for its wait and was not told of, and
// forgets what is blocked no more.
func (s *Service) TellBlocked(ctx context.Context) error {
	plan, err := planBlocks(ctx, s.read(), s.clock.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("reading what is blocked: %w", err)
	}

	if plan.empty() {
		return nil
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		// Read again: the scheduler or the sender may have written since.
		plan, err := planBlocks(ctx, q, now)
		if err != nil {
			return fmt.Errorf("reading what is blocked: %w", err)
		}

		return plan.write(ctx, q)
	})
}

// block is one thing blocked now. since is when its wait began, and due says the wait is over and it may be told.
type block struct {
	cause, subject, mark, bot string
	since                     int64
	wait                      time.Duration
	due                       bool
}

// item is the notice a block belongs to: finished pull requests are told by Bot, the others alone.
func (b block) item() string {
	if b.cause == blockedFinished {
		return blockedFinished + ":" + b.bot
	}

	return b.cause + ":" + b.subject
}

// blockPlan is what one pass writes.
type blockPlan struct {
	now, from int64
	start, on bool
	rows      []store.PushBlock
	put       []store.PushBlock
	forget    []store.PushBlock
	queue     []string
}

func planBlocks(ctx context.Context, q *store.Queries, now int64) (*blockPlan, error) {
	set, err := q.PushSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the push settings: %w", err)
	}

	p := &blockPlan{now: now, from: set.BlockedFrom.Int64, start: !set.BlockedFrom.Valid, on: set.Blocked == 1}
	if p.start {
		p.from = now
	}

	if p.rows, err = q.ListPushBlocks(ctx); err != nil {
		return nil, fmt.Errorf("reading the blocks told of: %w", err)
	}

	if err := p.waits(ctx, q); err != nil {
		return nil, err
	}

	turns, err := failedTurns(ctx, q, now)
	if err != nil {
		return nil, err
	}

	p.each(blockedTurn, blocksOf(turns))

	stalled, err := stalledTasks(ctx, q, now)
	if err != nil {
		return nil, err
	}

	p.each(blockedStalled, blocksOf(stalled))

	prs, err := heldRequests(ctx, q, now, true)
	if err != nil {
		return nil, err
	}

	p.each(blockedReviewLimit, blocksOf(prs.limited))
	p.finished(prs.finished)

	return p, nil
}

func (p *blockPlan) empty() bool {
	return !p.start && len(p.put) == 0 && len(p.forget) == 0 && len(p.queue) == 0
}

func (p *blockPlan) write(ctx context.Context, q *store.Queries) error {
	if p.start {
		if err := q.StartPushBlocks(ctx, sql.NullInt64{Int64: p.now, Valid: true}); err != nil {
			return fmt.Errorf("starting to tell of blocks: %w", err)
		}
	}

	for _, row := range p.forget {
		if err := q.DeletePushBlock(ctx, store.DeletePushBlockParams{Cause: row.Cause, Subject: row.Subject}); err != nil {
			return fmt.Errorf("forgetting the block of %s: %w", row.Subject, err)
		}
	}

	for _, row := range p.put {
		if err := putBlock(ctx, q, row); err != nil {
			return err
		}
	}

	for _, item := range p.queue {
		if err := queuePush(ctx, q, p.now, PushBlocked, item); err != nil {
			return err
		}
	}

	return nil
}

func putBlock(ctx context.Context, q *store.Queries, row store.PushBlock) error {
	if err := q.PutPushBlock(ctx, store.PutPushBlockParams(row)); err != nil {
		return fmt.Errorf("keeping the block of %s: %w", row.Subject, err)
	}

	return nil
}

// tell marks blocks told of and queues their notice, or, with the switch off or when the wait was over before the
// watcher first ran, only marks them: they are not told of later either. What was marked before is kept for a notice
// that is dropped.
func (p *blockPlan) tell(item string, blocks ...block) {
	told := int64(neverTold)
	if p.on && slices.ContainsFunc(blocks, func(b block) bool { return b.due && !p.old(b) }) {
		told = p.now
		p.queue = append(p.queue, item)
	}

	for _, b := range blocks {
		row, _ := p.known(b)
		p.put = append(p.put, store.PushBlock{
			Cause: b.cause, Subject: b.subject, Mark: b.mark, Item: item, BotID: b.bot, Since: b.since,
			ToldAt: sql.NullInt64{Int64: told, Valid: true}, ToldBefore: row.ToldAt,
		})
	}
}

func (p *blockPlan) old(b block) bool { return b.since+b.wait.Milliseconds() <= p.from }

// known is the row of a block that still goes on, the same mark.
func (p *blockPlan) known(b block) (store.PushBlock, bool) {
	i := slices.IndexFunc(p.rows, func(r store.PushBlock) bool {
		return r.Cause == b.cause && r.Subject == b.subject && r.Mark == b.mark
	})
	if i < 0 {
		return store.PushBlock{}, false
	}

	return p.rows[i], true
}

// forgetEnded forgets the rows of a cause that no block of now is.
func (p *blockPlan) forgetEnded(cause string, blocks []block) {
	for _, row := range p.rows {
		if row.Cause == cause && !slices.ContainsFunc(blocks, func(b block) bool {
			return b.subject == row.Subject && b.mark == row.Mark
		}) {
			p.forget = append(p.forget, row)
		}
	}
}

// each tells of the blocks of a cause one by one.
func (p *blockPlan) each(cause string, blocks []block) {
	p.forgetEnded(cause, blocks)

	for _, b := range blocks {
		if row, ok := p.known(b); b.due && (!ok || !row.ToldAt.Valid) {
			p.tell(b.item(), b)
		}
	}
}

// finished tells of a Bot's finished pull requests together: again only when one not told of has passed its wait, and
// those told of have all ended or the last notice is TellFinishedAgain old. Every notice names all that are held, so
// those told of before take its time: the day runs from it when the one it was for ends.
func (p *blockPlan) finished(held []heldRequest) {
	p.forgetEnded(blockedFinished, blocksOf(held))

	byBot := map[string][]block{}
	var bots []string

	for _, h := range held {
		if _, ok := byBot[h.bot]; !ok {
			bots = append(bots, h.bot)
		}

		byBot[h.bot] = append(byBot[h.bot], h.block)
	}

	for _, bot := range bots {
		var (
			last         int64
			tell, silent []block
			again        []store.PushBlock
			due          bool
		)

		for _, b := range byBot[bot] {
			row, _ := p.known(b)
			last = max(last, row.ToldAt.Int64)

			switch {
			case row.ToldAt.Int64 > neverTold:
				again = append(again, row)
			case b.since == 0:
				// Its checks run again: it is not finished now.
			case b.due && !row.ToldAt.Valid && (p.old(b) || !p.on):
				silent = append(silent, b)
			default:
				tell = append(tell, b)
				due = due || b.due && !row.ToldAt.Valid
			}
		}

		for _, b := range silent {
			p.tell(b.item(), b)
		}

		if due && (last == 0 || p.now-last >= TellFinishedAgain.Milliseconds()) {
			p.tell(blockedFinished+":"+bot, tell...)

			for _, row := range again {
				row.ToldBefore, row.ToldAt = row.ToldAt, sql.NullInt64{Int64: p.now, Valid: true}
				p.put = append(p.put, row)
			}
		}
	}
}

// waits tells of the Tasks the scheduler noted, by their Bot and reason. A Task that joins a notice still going on is
// not told of again. A block that ended counts for no notice: its row only says to the scheduler that it was told of.
func (p *blockPlan) waits(ctx context.Context, q *store.Queries) error {
	tasks, err := q.PushBlockTasks(ctx)
	if err != nil {
		return fmt.Errorf("reading the tasks that wait: %w", err)
	}

	now := map[string]store.PushBlockTasksRow{}
	for _, t := range tasks {
		now[t.Subject] = t
	}

	items := map[string][]store.PushBlock{}
	var order []string

	for _, row := range p.rows {
		if row.Cause != blockedWait {
			continue
		}

		task, ok := now[row.Subject]
		cleared, ready := row.ClearedAt.Valid, TaskStatus(task.Status) == TaskReady

		switch {
		case !ok, task.Ending == 1, TaskStatus(task.Status).terminal(),
			cleared && !ready && p.now-row.ClearedAt.Int64 >= UnplaceableAfter.Milliseconds(),
			!cleared && !ready && !row.ToldAt.Valid:
			p.forget = append(p.forget, row)

			continue
		case !cleared && !ready:
			row.ClearedAt = sql.NullInt64{Int64: p.now, Valid: true}
			p.put = append(p.put, row)

			continue
		case cleared:
			continue
		}

		if _, ok := items[row.Item]; !ok {
			order = append(order, row.Item)
		}

		items[row.Item] = append(items[row.Item], row)
	}

	for _, item := range order {
		var last int64

		due, old := false, true

		for _, row := range items[item] {
			last = max(last, row.ToldAt.Int64)

			if passed := row.Since + UnplaceableAfter.Milliseconds(); !row.ToldAt.Valid && passed <= p.now {
				due, old = true, old && passed <= p.from
			}
		}

		if !due {
			continue
		}

		told := last
		if last == 0 && p.on && !old {
			told = p.now
			p.queue = append(p.queue, item)
		}

		for _, row := range items[item] {
			if !row.ToldAt.Valid {
				row.ToldAt = sql.NullInt64{Int64: told, Valid: true}
				p.put = append(p.put, row)
			}
		}
	}

	return nil
}

// blocked is what holds a block: a chat, a Task or a pull request with its words.
type blocked interface{ of() block }

func (b block) of() block { return b }

func blocksOf[T blocked](all []T) []block {
	out := make([]block, len(all))
	for i, b := range all {
		out[i] = b.of()
	}

	return out
}

// failedTurn is a chat whose turn ended in an error and whose Bot wrote nothing after it. The Bot's last message names
// it: more failures before the Bot answers are the same block, whose wait runs from the last.
type failedTurn struct {
	block

	title, text string
}

func failedTurns(ctx context.Context, q *store.Queries, now int64) ([]failedTurn, error) {
	rows, err := q.FailedTurns(ctx, store.FailedTurnsParams{
		Since: now - blockedTurnWindow.Milliseconds(), Compaction: ChatCompactFailedPrefix,
	})
	if err != nil {
		return nil, fmt.Errorf("reading the failed turns: %w", err)
	}

	out := make([]failedTurn, 0, len(rows))
	for _, r := range rows {
		out = append(out, failedTurn{title: r.Title, text: r.Text, block: block{
			cause: blockedTurn, subject: r.ChatID, mark: strconv.FormatInt(r.Mark, 10), bot: r.BotID, since: r.CreatedAt,
			wait: TellFailedTurnAfter, due: r.Running == 0 && now-r.CreatedAt >= TellFailedTurnAfter.Milliseconds(),
		}})
	}

	return out, nil
}

type stalledTask struct {
	block

	title string
	run   store.Run
}

func stalledTasks(ctx context.Context, q *store.Queries, now int64) ([]stalledTask, error) {
	rows, err := q.StalledTasks(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the stalled tasks: %w", err)
	}

	out := make([]stalledTask, 0, len(rows))
	for _, r := range rows {
		out = append(out, stalledTask{title: r.Title, run: r.Run, block: block{
			cause: blockedStalled, subject: r.TaskID, mark: strconv.FormatInt(r.StalledAt, 10), since: r.StalledAt,
			wait: TellHeldAfter, due: now-r.StalledAt >= TellHeldAfter.Milliseconds(),
		}})
	}

	return out, nil
}

// heldRequest is an open pull request of an open Run that waits for the owner.
type heldRequest struct {
	block

	url, taskID string
	run         store.Run
}

type heldRequestsNow struct{ finished, limited []heldRequest }

// heldRequests are the open pull requests of the open Runs that are finished, a correct verdict at their head, and
// those whose review rounds are used up with nothing done since. A finished one whose checks do not pass now has no
// since. A state not read lately is not told of: only the newest Dispatch of a Run is read again, and none of a
// finished Run. The review limit is read only with limits.
func heldRequests(ctx context.Context, q *store.Queries, now int64, limits bool) (heldRequestsNow, error) {
	var (
		out       heldRequestsNow
		reviewers []store.Task
		asked     bool
	)

	rows, err := q.OpenRunPullRequests(ctx)
	if err != nil {
		return out, fmt.Errorf("reading the open pull requests: %w", err)
	}

	// Several Dispatches may have read one: the last made says whose it is, the last read how it is.
	byURL := map[string]*store.OpenRunPullRequestsRow{}
	var urls []string

	for i := range rows {
		key := strings.ToLower(rows[i].Url)

		pr, ok := byURL[key]
		if !ok {
			byURL[key] = &rows[i]
			urls = append(urls, key)
		} else if rows[i].ReadAt.Int64 > pr.ReadAt.Int64 {
			pr.Head, pr.HeadAt, pr.GreenAt, pr.ReadAt = rows[i].Head, rows[i].HeadAt, rows[i].GreenAt, rows[i].ReadAt
		}
	}

	waits, err := readWaits(ctx, q)
	if err != nil {
		return out, err
	}

	for _, key := range urls {
		pr := byURL[key]

		verdicts, err := q.ListReviewVerdicts(ctx, pr.Url)
		if err != nil {
			return out, fmt.Errorf("reading the review verdicts of %s: %w", pr.Url, err)
		}

		verdicts = slices.DeleteFunc(verdicts, func(v store.ReviewVerdict) bool { return v.Verdict == "blocked" })
		if len(verdicts) == 0 || pr.Head == "" {
			continue
		}

		bot, _, _, err := runBot(ctx, q, pr.Run)
		if err != nil {
			return out, err
		}

		held := heldRequest{url: pr.Url, taskID: pr.TaskID, run: pr.Run}
		fresh := now-pr.ReadAt.Int64 <= heldRequestFresh.Milliseconds()

		if v := verdictOfHead(verdicts, pr.Head); v != nil && v.Verdict == "correct" {
			held.block = block{cause: blockedFinished, subject: key, mark: pr.Head, bot: bot, wait: TellHeldAfter}
			// While the Bot waits for the owner's word on it, he has that notice; its hour starts when the wait closes.
			if pr.GreenAt.Valid && !waits.open[key] {
				held.since = max(pr.GreenAt.Int64, v.CreatedAt, waits.closed[key])
				held.due = fresh && now-held.since >= TellHeldAfter.Milliseconds()
			}

			out.finished = append(out.finished, held)

			continue
		}

		newest := verdicts[0]
		since := max(newest.CreatedAt, pr.HeadAt.Int64)

		if !limits || newest.Verdict != "incorrect" || now-since < TellHeldAfter.Milliseconds() {
			continue
		}

		if !asked {
			if reviewers, err = q.ReviewerTasksOfOpenRuns(ctx); err != nil {
				return out, fmt.Errorf("reading the reviewer tasks of the open runs: %w", err)
			}

			asked = true
		}

		reached, last, err := stuckAtReviewLimit(ctx, q, pr, verdicts, reviewers)
		if err != nil {
			return out, err
		}

		if since = max(since, last); reached {
			held.block = block{
				cause: blockedReviewLimit, subject: key, mark: newest.HeadSha + "@" + strconv.FormatInt(newest.CreatedAt, 10) +
					"@" + pr.Head, bot: bot, since: since, wait: TellHeldAfter,
				due: fresh && now-since >= TellHeldAfter.Milliseconds(),
			}
			out.limited = append(out.limited, held)
		}
	}

	return out, nil
}

// waitedOn is the pull requests the Bots' waits for the owner's word hold, by address: those of an open wait, and
// when the last wait on each closed.
type waitedOn struct {
	open   map[string]bool
	closed map[string]int64
}

func readWaits(ctx context.Context, q *store.Queries) (waitedOn, error) {
	out := waitedOn{open: map[string]bool{}, closed: map[string]int64{}}

	rows, err := q.Waits(ctx)
	if err != nil {
		return out, fmt.Errorf("reading what the Bots wait for: %w", err)
	}

	for _, row := range rows {
		var w inboxstore.Wait
		if err := json.Unmarshal([]byte(row.Wait), &w); err != nil {
			return out, fmt.Errorf("reading a wait: %w", err)
		}

		for _, address := range w.Holds {
			key := strings.ToLower(address)

			switch {
			case row.ClosedAt.Valid:
				out.closed[key] = max(out.closed[key], row.ClosedAt.Int64)
			case row.AssigneeKind == inboxstore.Me:
				out.open[key] = true
			}
		}
	}

	return out, nil
}

// stuckAtReviewLimit reports whether a pull request's review rounds are used up and no Task works on it, with when a
// Task on its branch last changed.
func stuckAtReviewLimit(ctx context.Context, q *store.Queries, pr *store.OpenRunPullRequestsRow,
	verdicts []store.ReviewVerdict, reviewers []store.Task,
) (bool, int64, error) {
	kindOf := registeredKind(ctx, q)
	for _, t := range reviewers {
		if !TaskStatus(t.Status).terminal() && strings.EqualFold(specReviewTarget(t.Spec, kindOf), pr.Url) {
			return false, 0, nil
		}
	}

	pushing, err := q.TasksPushingToOfOpenRuns(ctx, store.TasksPushingToOfOpenRunsParams{
		RepoHost: pr.Run.RepoHost.String, Repo: or(pr.PushRepo.String, pr.Run.Repo.String),
		Branch: TaskPushBranch(pr.TaskID, pr.PushBranch.String),
	})
	if err != nil {
		return false, 0, fmt.Errorf("reading the tasks on the branch of %s: %w", pr.Url, err)
	}

	var last int64

	for _, t := range pushing {
		if !TaskStatus(t.Status).terminal() {
			return false, 0, nil
		}

		last = max(last, t.UpdatedAt)
	}

	reached, err := reviewLimitReached(ctx, q, pr.Run.ID, pr.Url, verdicts, reviewers)

	return reached, last, err
}

// waitBlocks is what the scheduler keeps of the Tasks a pass leaves ready, for the watcher.
type waitBlocks struct {
	from int64
	rows map[string]store.PushBlock
}

// readWaitBlocks is nil until the watcher first ran.
func readWaitBlocks(ctx context.Context, q *store.Queries) (*waitBlocks, error) {
	set, err := q.PushSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the push settings: %w", err)
	}

	if !set.BlockedFrom.Valid {
		return nil, nil //nolint:nilnil // nothing is kept yet, which note takes
	}

	rows, err := q.ListPushBlocks(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the tasks noted as blocked: %w", err)
	}

	w := &waitBlocks{from: set.BlockedFrom.Int64, rows: map[string]store.PushBlock{}}

	for _, row := range rows {
		if row.Cause == blockedWait {
			w.rows[row.Subject] = row
		}
	}

	return w, nil
}

// noteBlocked notes whether a Task this pass leaves ready is blocked: for reason, which the pass found, unless it ends
// by itself. Of those that do, low disk is told of too (the owner's: two Tasks sat an hour on it, 2026-12-27), and so
// is a rest of every account the Task may use while no other entry of its chain only waits for room.
func (p *placement) noteBlocked(ctx context.Context, q *store.Queries, now int64, task store.Task, run store.Run,
	r resolved, reason string, tried []string,
) error {
	if p.told == nil {
		return nil
	}

	switch {
	case reason == "" || reason == ReasonAccountsCooling || reason == ReasonUsageLimit:
		rest, err := p.accountsRest(ctx, q, task, r)
		if err != nil {
			return err
		}

		if reason = ""; rest && !slices.ContainsFunc(tried, entryFreesByItself) {
			reason = ReasonAccountsCooling
		}
	case reason != ReasonNodesLowDisk && resolvesByItself(reason):
		reason = ""
	}

	return p.told.note(ctx, q, now, task, run, reason)
}

// accountsRest reports whether every account a Task may use on its entry rests: its own when it resumes a session
// bound to it, else all its runtime's.
func (p *placement) accountsRest(ctx context.Context, q *store.Queries, task store.Task, r resolved) (bool, error) {
	bound, err := taskBoundToAccount(ctx, q, p, task, r)
	if err != nil || !bound {
		return p.accountsCoolingUntil(r) != 0, err
	}

	conv, _, err := openConversation(ctx, q, task.ID)
	if err != nil {
		return false, err
	}

	_, _, _, rests := p.accountCoolingFor(conv.Runtime, conv.AccountRef, r.model)

	return rests, nil
}

// note keeps that a Task is blocked for reason, "" for not blocked, and writes only when that changed. A Task told of
// keeps its notice while its block goes on, whatever the reason turns to. Once it waits only for room or has started,
// the block has ended and the next one is new, with its own wait, unless the same accounts rest again (restsAgain).
func (w *waitBlocks) note(ctx context.Context, q *store.Queries, now int64, task store.Task, run store.Run,
	reason string,
) error {
	if w == nil {
		return nil
	}

	row, known := w.rows[task.ID]
	ended := known && row.ClearedAt.Valid

	switch {
	case reason == "" && (!known || ended):
		return nil
	case reason == "" && !row.ToldAt.Valid:
		delete(w.rows, task.ID)

		if err := q.DeletePushBlock(ctx, store.DeletePushBlockParams{Cause: blockedWait, Subject: task.ID}); err != nil {
			return fmt.Errorf("forgetting the block of task %s: %w", task.ID, err)
		}

		return nil
	case reason == "":
		row.ClearedAt = sql.NullInt64{Int64: now, Valid: true}
	case !known, ended && !restsAgain(now, row, reason):
		bot, _, _, err := runBot(ctx, q, run)
		if err != nil {
			return err
		}

		since := now
		if !ended {
			since = w.since(now, task, reason)
		}

		row = store.PushBlock{
			Cause: blockedWait, Subject: task.ID, Item: waitItem(bot, reason), BotID: bot, Reason: reason, Since: since,
		}
	case ended:
		row.ClearedAt = sql.NullInt64{}
	case row.ToldAt.Valid, row.Reason == reason:
		return nil
	default:
		row.Reason, row.Item = reason, waitItem(row.BotID, reason)
	}

	w.rows[task.ID] = row

	return putBlock(ctx, q, row)
}

// restsAgain reports whether a Task told of for accounts that rest is back at it within UnplaceableAfter: a rest ran
// out, and the vendor refused the first worker to try, this Task's or another's. That is one block, or each try would be
// a notice, and a retry after a limit is not told of (owner, 2026-12-28, #3023).
func restsAgain(now int64, row store.PushBlock, reason string) bool {
	return row.Reason == ReasonAccountsCooling && reason == ReasonAccountsCooling &&
		now-row.ClearedAt.Int64 < UnplaceableAfter.Milliseconds()
}

// since is when a Task's block began: for a wait that is escalated the time the escalation counts from (unplaceable),
// else now. A Task found blocked as the watcher first runs is as old as its wait.
func (w *waitBlocks) since(now int64, task store.Task, reason string) int64 {
	switch {
	case !resolvesByItself(reason):
		return waitingSince(task)
	case now-w.from <= TellBlockedEvery.Milliseconds():
		return task.UpdatedAt
	default:
		return now
	}
}

// waitItem names the notice of a Bot's Tasks that wait for one reason, whose text may be long.
func waitItem(bot, reason string) string {
	sum := sha256.Sum256([]byte(bot + "\x00" + reason))

	return blockedWait + ":" + hex.EncodeToString(sum[:12])
}

// blockedNotice reads the words of a notice of blocked work, from what is blocked when it is sent.
func (s *Service) blockedNotice(ctx context.Context, item string) (PushNotice, error) {
	q, now := s.read(), s.clock.Now().UnixMilli()

	if on, err := s.BlockedPush(ctx); err != nil || !on {
		return PushNotice{}, err
	}

	rows, err := q.ListPushBlocks(ctx)
	if err != nil {
		return PushNotice{}, fmt.Errorf("reading the blocks told of: %w", err)
	}

	// A row not marked told is a block that began after the notice was queued: it has its own wait.
	rows = slices.DeleteFunc(rows, func(r store.PushBlock) bool { return r.Item != item || !r.ToldAt.Valid })
	if len(rows) == 0 {
		return PushNotice{}, nil
	}

	row := rows[0]
	same := func(b block) bool { return b.due && b.subject == row.Subject && b.mark == row.Mark }

	switch row.Cause {
	case blockedTurn:
		turns, err := failedTurns(ctx, q, now)
		if i := slices.IndexFunc(turns, func(t failedTurn) bool { return same(t.block) }); i >= 0 {
			return s.failedTurnNotice(ctx, turns[i])
		}

		return PushNotice{}, err
	case blockedStalled:
		tasks, err := stalledTasks(ctx, q, now)
		if i := slices.IndexFunc(tasks, func(t stalledTask) bool { return same(t.block) }); i >= 0 {
			return s.stalledNotice(ctx, q, tasks[i])
		}

		return PushNotice{}, err
	case blockedReviewLimit:
		prs, err := heldRequests(ctx, q, now, true)
		if i := slices.IndexFunc(prs.limited, func(h heldRequest) bool { return same(h.block) }); i >= 0 {
			return s.reviewLimitNotice(ctx, prs.limited[i])
		}

		return PushNotice{}, err
	case blockedFinished:
		prs, err := heldRequests(ctx, q, now, false)
		if err != nil {
			return PushNotice{}, err
		}

		held := slices.DeleteFunc(prs.finished, func(h heldRequest) bool { return h.item() != item || h.since == 0 })

		// The notice is for a pull request not told of before whose wait is over; the others are only counted with it.
		if !slices.ContainsFunc(held, func(h heldRequest) bool {
			return h.due && slices.ContainsFunc(rows, func(r store.PushBlock) bool {
				return r.Subject == h.subject && r.Mark == h.mark && r.ToldAt.Int64 != neverTold && !r.ToldBefore.Valid
			})
		}) {
			return PushNotice{}, nil
		}

		return s.finishedNotice(ctx, held)
	default:
		return s.waitNotice(ctx, q, rows)
	}
}

func (s *Service) failedTurnNotice(ctx context.Context, t failedTurn) (PushNotice, error) {
	who, err := s.botName(ctx, t.bot)
	if err != nil {
		return PushNotice{}, err
	}

	return PushNotice{
		Waiting: true, Title: who + " stopped on an error", Path: "/chats/" + t.subject,
		Body: fmt.Sprintf("“%s” has had no answer since %s. %s\nSend a message to try again.",
			cutBytes(t.title, 80), s.clockTime(t.since), cutBytes(t.text, 600)),
	}, nil
}

func (s *Service) stalledNotice(ctx context.Context, q *store.Queries, t stalledTask) (PushNotice, error) {
	bot, _, _, err := runBot(ctx, q, t.run)
	if err != nil {
		return PushNotice{}, err
	}

	who, err := s.blockedBot(ctx, bot)
	if err != nil {
		return PushNotice{}, err
	}

	title, err := s.taskTitle(ctx, t.subject, t.title)
	if err != nil {
		return PushNotice{}, err
	}

	return PushNotice{
		Waiting: true, Title: who + ": a worker makes no progress", Path: blockedPath(t.run, t.subject),
		Body: fmt.Sprintf("“%s” has shown no progress since %s. Ask for its state in the chat, or stop it.",
			title, s.clockTime(t.since)),
	}, nil
}

func (s *Service) reviewLimitNotice(ctx context.Context, h heldRequest) (PushNotice, error) {
	who, err := s.blockedBot(ctx, h.bot)
	if err != nil {
		return PushNotice{}, err
	}

	return PushNotice{
		Waiting: true, Title: who + ": a pull request needs your decision", Path: blockedPath(h.run, h.taskID),
		Body: fmt.Sprintf("%s used its %d review rounds, the last found it incorrect, and nothing was done on it since %s. "+
			"Ask for one more round, merge it as it is, or stop.", requestName(h.url), maxReviewRounds, s.clockTime(h.since)),
	}, nil
}

func (s *Service) finishedNotice(ctx context.Context, held []heldRequest) (PushNotice, error) {
	if len(held) == 0 {
		return PushNotice{}, nil
	}

	slices.SortStableFunc(held, func(a, b heldRequest) int { return int(a.since - b.since) })

	who, err := s.blockedBot(ctx, held[0].bot)
	if err != nil {
		return PushNotice{}, err
	}

	names := make([]string, len(held))
	for i, h := range held {
		names[i] = requestName(h.url)
	}

	return PushNotice{
		Waiting: true, Title: fmt.Sprintf("%s holds %s", who, plural(len(held), "finished pull request")),
		Path: blockedPath(held[0].run, held[0].taskID),
		Body: fmt.Sprintf("Reviewed correct with green checks, and not merged, the first since %s: %s. "+
			"Say in the chat to merge, or what to wait for.", s.clockTime(held[0].since), strings.Join(names, ", ")),
	}, nil
}

func (s *Service) waitNotice(ctx context.Context, q *store.Queries, rows []store.PushBlock) (PushNotice, error) {
	tasks, err := q.PushBlockTasks(ctx)
	if err != nil {
		return PushNotice{}, fmt.Errorf("reading the tasks that wait: %w", err)
	}

	rows = slices.DeleteFunc(rows, func(r store.PushBlock) bool {
		return r.ClearedAt.Valid || !slices.ContainsFunc(tasks, func(t store.PushBlockTasksRow) bool {
			return t.Subject == r.Subject && t.Ending == 0 && TaskStatus(t.Status) == TaskReady
		})
	})
	if len(rows) == 0 {
		return PushNotice{}, nil
	}

	first := rows[0]

	who, err := s.blockedBot(ctx, first.BotID)
	if err != nil {
		return PushNotice{}, err
	}

	task, err := q.GetTask(ctx, first.Subject)
	if err != nil {
		return PushNotice{}, notFound(err, "task", first.Subject)
	}

	run, err := q.GetRun(ctx, task.RunID)
	if err != nil {
		return PushNotice{}, notFound(err, "run", task.RunID)
	}

	name := "“" + cutBytes(or(task.Title.String, firstLine(task.Spec)), 120) + "”"
	title := who + ": a Task cannot start"

	if len(rows) > 1 {
		title = fmt.Sprintf("%s: %d Tasks cannot start", who, len(rows))
		name += fmt.Sprintf(" and %d more", len(rows)-1)
	}

	why, what := waitWords(first.Reason)

	return PushNotice{
		Waiting: true, Title: title, Path: blockedPath(run, task.ID),
		Body: fmt.Sprintf("%s: %s, since %s. %s", name, why, s.clockTime(first.Since), what),
	}, nil
}

// waitWords says why a Task cannot start and what the owner can do.
func waitWords(reason string) (why, what string) {
	switch {
	case reason == ReasonAccountsCooling:
		return "every account it may use rests", "Sign in to another account, or wait for the reset."
	case reason == ReasonLoginRequired:
		return "its accounts must be signed in again", "Sign in again in Settings, Accounts."
	case reason == ReasonNoAccount:
		return "no account can run it", "Sign in to one in Settings, Accounts."
	case reason == ReasonNodesLowDisk:
		return "every node it can run on is low on disk", "Free disk space on a node, or connect another one."
	case reason == ReasonNodesLowMemory:
		return "every node it can run on is low on memory", "Free memory on a node, or connect another one."
	case reason == ReasonNoNode:
		return "no connected node can run it", "Connect a node that has its agent."
	case reason == ReasonNoNodeFits:
		return "it is larger than every node", "Connect a larger node, or ask for a smaller Task."
	case strings.HasPrefix(reason, ReasonNoNodeReaches):
		return "no connected node reaches " + strings.TrimPrefix(reason, ReasonNoNodeReaches), "Connect one that does."
	case strings.HasPrefix(reason, ReasonNoNodeHasTool):
		return "no connected node has " + strings.TrimPrefix(reason, ReasonNoNodeHasTool), "Install it on a node."
	default:
		return cutBytes(reason, 600), "Open the Task to change what it runs on."
	}
}

// blockedBot names a Bot, or the owner's own Runs, which have none.
func (s *Service) blockedBot(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "Your Runs", nil
	}

	return s.botName(ctx, id)
}

func (s *Service) taskTitle(ctx context.Context, id, title string) (string, error) {
	if title == "" {
		task, err := s.GetTask(ctx, id)
		if err != nil {
			return "", err
		}

		title = firstLine(task.Spec)
	}

	return cutBytes(title, 120), nil
}

// blockedPath opens a Run's chat, or the Task when it has none.
func blockedPath(run store.Run, taskID string) string {
	if run.ChatID.Valid {
		return "/chats/" + run.ChatID.String
	}

	return "/team?task=" + taskID
}

// requestName is owner/name#N, or the URL when it is not read as one.
func requestName(url string) string {
	r, ok := githost.ParseRequest(url, githost.KnownKind)
	if !ok {
		return url
	}

	return fmt.Sprintf("%s#%d", r.Repo.Path, r.Number)
}

// clockTime is a time in the owner's zone, with its day when it is not today.
func (s *Service) clockTime(ms int64) string {
	zone, layout := s.ownerZone, "15:04"
	if zone == nil {
		zone, layout = time.UTC, "15:04 UTC"
	}

	at := millis(ms).In(zone)
	if at.Format(time.DateOnly) != s.clock.Now().In(zone).Format(time.DateOnly) {
		layout += " on 2 January"
	}

	return at.Format(layout)
}
