package inboxstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// A worker's question the coordinator left unanswered (issue #2557): once it has waited QuestionInboxAfter (the
// orchestration root's), the owner's Inbox gets one open item for it, given to him, which closes when the question is
// answered or ends. The item holds the question's key for good, so the question never gets a second one, as an
// account notice keeps its key (TellAccount). t3code and OpenClaw take an ask nobody answered to the user the same
// way; the item is the Inbox's, so the owner sees it with the rest of what needs him.

var questionActor = Actor{Kind: System, ID: "questions"}

// questionHash marks the key as a question item's, never a create's request hash (requestHash's sha256).
const questionHash = "question"

// QuestionKey is the key of a worker question's item.
func QuestionKey(questionID string) string { return systemKeyPrefix + "question:" + questionID }

// WaitingQuestion is a worker's question the coordinator has not answered.
type WaitingQuestion struct {
	ID     string
	RunID  string
	TaskID string
	// ChatID is the chat of the Run's coordinator, when a Bot coordinates it.
	ChatID string
	Header string
	Text   string
}

// AddQuestionTx opens the item of a waiting question, in the transaction that finds it waiting.
func (s *Store) AddQuestionTx(ctx context.Context, q *store.Queries, now int64, w WaitingQuestion) (string, error) {
	source, sourceID := FromChat, w.ChatID
	if sourceID == "" {
		source, sourceID = FromRoutine, w.RunID
	}

	ref, err := optionalJSON(&Link{Kind: LinkRun, Ref: w.RunID, Label: "Run"})
	if err != nil {
		return "", err
	}

	asked := strings.TrimSpace(w.Header)
	if asked == "" {
		asked = strings.TrimSpace(w.Text)
	}

	notes := fmt.Sprintf("A worker on task %s asked its coordinator, which has not answered:\n\n%s\n\n"+
		"Answer it with `hypomnema questions answer %s`, or on the Run's page. This item closes once the question "+
		"is answered or ends.", w.TaskID, w.Text, w.ID)

	id := s.newID("tdo")
	if err := q.InsertTodo(ctx, store.InsertTodoParams{
		ID: id, Title: truncate("Answer a worker's question: "+asked, MaxTitle), Notes: truncate(notes, MaxNotes),
		DueKind: DueNone, AssigneeKind: Me, State: Open, SourceKind: source, SourceID: sourceID, SourceRef: ref,
		CreatedByKind: questionActor.Kind, CreatedBy: questionActor.ID,
		IdempotencyKey: nullString(QuestionKey(w.ID)), IdempotencyHash: nullString(questionHash), Now: now,
	}); err != nil {
		return "", fmt.Errorf("adding the item of question %s: %w", w.ID, err)
	}

	row, err := q.GetTodo(ctx, id)
	if err != nil {
		return "", fmt.Errorf("reading the item of question %s: %w", w.ID, err)
	}

	if err := addEvent(ctx, q, id, now, 1, questionActor, EventCreated, map[string]any{}, fields(row)); err != nil {
		return "", err
	}

	return id, queuePush(ctx, q, now, questionActor, id)
}

// CloseQuestionsTx closes the open items of the questions that are no longer open: done when one was answered,
// dropped when it ended unanswered. An item the owner or a Bot moved on from open is theirs to close.
func (s *Store) CloseQuestionsTx(ctx context.Context, q *store.Queries, now int64) error {
	rows, err := q.QuestionTodosToClose(ctx)
	if err != nil {
		return fmt.Errorf("reading the items of questions that ended: %w", err)
	}

	for _, r := range rows {
		cur, err := q.GetTodo(ctx, r.ID)
		if err != nil {
			return fmt.Errorf("reading to-do %s: %w", r.ID, err)
		}

		state, reason := Done, "The question was answered by the "+r.AnsweredBy.String+"."
		if r.QuestionStatus != "answered" {
			state, reason = Dropped, "The question ended unanswered ("+r.CancelReason.String+")."
		}

		c := Change{Actor: questionActor, ID: r.ID, Revision: int(cur.Revision)}
		if _, err := s.changeTx(ctx, q, now, c, EventState,
			func(_ *store.Queries, _ store.Todo, next *store.Todo, now int64) (map[string]any, error) {
				next.State = state
				if state == Done {
					// The owner answered it, or the coordinator, which may be a Bot or a person's token: left unsaid.
					next.DoneByKind, next.DoneBy = sql.NullString{}, sql.NullString{}
					if r.AnsweredBy.String == "owner" {
						next.DoneByKind = nullString(Me)
					}
				}

				closeFields(next, questionActor, "", reason, "[]", now)

				return map[string]any{"question": r.QuestionID, "reason": reason}, nil
			}); err != nil {
			return err
		}
	}

	return nil
}
