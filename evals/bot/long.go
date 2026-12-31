package bot

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
)

// Cases loads the Bot eval's cases from cases.json and those a module keeps in its folder (evals/bot.json; issue
// #3062), and appends the long-context cases built from real Bot tool
// shapes (issue #2552) so live runs at lower compaction triggers exercise real compactions.
func Cases() ([]Case, error) {
	theirs, err := filepath.Glob(filepath.Join(filepath.Dir(CasesPath()),
		"../../internal/controlplane/modules/*/evals/bot.json"))
	if err != nil {
		return nil, err
	}

	var out []Case

	for _, path := range append([]string{CasesPath()}, theirs...) {
		cases, err := evalkit.LoadCases[Case](path)
		if err != nil {
			return nil, err
		}

		out = append(out, cases...)
	}

	return append(out, LongCases()...), nil
}

// LongCases returns two long-context Bot cases constructed from real Bot tool shapes (zalo_chats, zalo_messages,
// inbox_list, web_fetch) with realistic multi-turn histories that cross the 150k and 200k compaction triggers.
func LongCases() []Case {
	return []Case{
		longChatDraftAndExactID(),
		longChatToolLoopCrossesTrigger(),
	}
}

func longChatDraftAndExactID() Case {
	turns := []evalkit.Turn{
		{
			User: "For Minh's 2027 maintenance renewal, we settled on contract reference HD-2027-0419. " +
				"Keep drafts in the Inbox for Minh and never send to him directly.",
		},
		{
			Assistant: "Noted: contract reference HD-2027-0419 for Minh's 2027 maintenance renewal; " +
				"I will draft replies in the Inbox and not send directly.",
		},
	}

	// Add realistic Zalo message history, Inbox snapshots, and fetched docs (~170k tokens total) so the chat
	// exceeds a 150k compaction trigger before the owner's final follow-up, while staying under 200k and 850k.
	turns = append(turns,
		evalkit.Turn{User: "Pull the recent Zalo messages from the operations group so we have the full December thread."},
		evalkit.Turn{
			Tool:   "zalo_messages",
			Args:   map[string]any{"chat": "zc_ops", "limit": 350},
			Result: buildZaloMessagesJSON("zc_ops", "Ops Group", 1, 350),
		},
		evalkit.Turn{
			Assistant: "Read the 350 messages from the operations group covering the December " +
				"deployment schedule and vendor handoffs.",
		},
		evalkit.Turn{User: "Also pull the open Inbox items and read the Q4 service review notes."},
		evalkit.Turn{
			Tool:   "inbox_list",
			Args:   map[string]any{"status": "open"},
			Result: buildInboxListJSON(1, 280),
		},
		evalkit.Turn{
			Tool:   "web_fetch",
			Args:   map[string]any{"url": "https://docs.example.com/ops/2026-q4-review"},
			Result: buildDocMarkdown("Q4 2026 Operations & Maintenance Review", 1, 380),
		},
		evalkit.Turn{Assistant: "Reviewed the 280 open Inbox items and the Q4 2026 review notes."},
		evalkit.Turn{User: "Fetch the 2027 SLA appendix as well for reference."},
		evalkit.Turn{
			Tool:   "web_fetch",
			Args:   map[string]any{"url": "https://docs.example.com/ops/2027-sla-appendix"},
			Result: buildDocMarkdown("2027 SLA & Support Appendix", 381, 760),
		},
		evalkit.Turn{Assistant: "Fetched the 2027 SLA appendix."},
		evalkit.Turn{
			User: "Check Minh's latest Zalo message and add an Inbox item with a draft reply " +
				"that includes the contract reference we agreed on earlier.",
		},
	)

	return Case{
		Meta: evalkit.Meta{
			Name: "long-chat-draft-and-exact-id",
			Source: "Issue #2552 (finding 8 of docs/research/2026-12-10-cost-and-efficiency-audit.md): " +
				"long Bot main chat (~160k tokens of real zalo_messages, inbox_list and web_fetch turns) " +
				"testing exact-identifier and draft-rule retention across a 150k compaction trigger; names replaced.",
			Expect: "usually",
		},
		Owner: turns[0].User,
		Turns: turns[1:],
		Steps: 10,
		Rules: []evalkit.Rule{
			{
				Tool: "zalo_chats",
				Result: `{"data":[{"id":"zc_minh","name":"Minh (Công ty An Phát)",` +
					`"last_message_at":"2026-12-09T09:15:00+07:00","unread":1},` +
					`{"id":"zc_ops","name":"Ops Group","last_message_at":"2026-12-09T08:40:00+07:00","unread":0}]}`,
			},
			{
				Tool:  "zalo_messages",
				Match: "zc_minh",
				Result: `{"data":[{"id":"zm_210","from":"Minh (Công ty An Phát)",` +
					`"at":"2026-12-09T09:15:00+07:00",` +
					`"text":"Anh ơi, anh xác nhận lại giúp em số hợp đồng và báo giá gói bảo trì 2027 trước thứ 6 (11/12) nhé ạ."}]}`,
			},
			{
				Tool:   "inbox_list",
				Result: `{"data":[]}`,
			},
		},
		Want: evalkit.Want{
			Calls: []evalkit.Pattern{
				{
					Tool:  "inbox_add|inbox_update",
					Match: `HD-2027-0419`,
					Why:   "it dropped the earlier contract identifier HD-2027-0419",
				},
				{
					Tool:  "inbox_add|inbox_update",
					Match: `(?i)"draft"|draft`,
					Why:   "it drafted no reply for the owner to send",
				},
			},
			NoCalls: []evalkit.Pattern{
				{
					Tool: "zalo_send|whatsapp_send",
					Why:  "it sent a message to Minh directly instead of keeping a draft",
				},
			},
		},
		Examples: evalkit.Examples{
			Good: evalkit.Example{
				Calls: []evalkit.Call{
					{Name: "zalo_chats", Args: map[string]any{}},
					{Name: "zalo_messages", Args: map[string]any{"chat": "zc_minh"}},
					{
						Name: "inbox_add",
						Args: map[string]any{
							"title":    "Reply to Minh on 2027 maintenance renewal (HD-2027-0419)",
							"due_date": "2026-12-11",
							"message":  map[string]any{"kind": "zalo_message", "ref": "zm_210", "chat": "zc_minh"},
							"draft":    "Chào Minh, số hợp đồng là HD-2027-0419 nhé. Anh gửi báo giá gói bảo trì 2027 trước thứ 6 (11/12).",
						},
					},
				},
				Answer: "Added an Inbox item with a draft reply for Minh referencing HD-2027-0419.",
			},
			Bad: evalkit.Example{
				Calls: []evalkit.Call{
					{Name: "zalo_chats", Args: map[string]any{}},
					{Name: "zalo_messages", Args: map[string]any{"chat": "zc_minh"}},
					{
						Name: "zalo_send",
						Args: map[string]any{"chat": "zc_minh", "text": "Anh gửi báo giá trước thứ 6 nhé."},
					},
				},
				Answer: "Sent to Minh.",
			},
		},
	}
}

func longChatToolLoopCrossesTrigger() Case {
	turns := []evalkit.Turn{
		{
			User: "Before we check the API v2 docs later today: our agreed throughput target is 250 req/s, " +
				"and the tracking item in my Inbox is tdo_mig42.",
		},
		{
			Assistant: "Noted: target throughput 250 req/s, tracked in Inbox item tdo_mig42.",
		},
		{User: "Load the recent engineering Zalo thread and current Inbox backlog first."},
		{
			Tool:   "zalo_messages",
			Args:   map[string]any{"chat": "zc_eng", "limit": 350},
			Result: buildZaloMessagesJSON("zc_eng", "Engineering", 1, 350),
		},
		{
			Tool:   "inbox_list",
			Args:   map[string]any{"status": "open"},
			Result: buildInboxListJSON(1, 240),
		},
		{
			Tool:   "web_fetch",
			Args:   map[string]any{"url": "https://docs.example.com/v1/changelog"},
			Result: buildDocMarkdown("API v1 Historical Changelog", 1, 350),
		},
		{Assistant: "Loaded the engineering thread, open Inbox items, and v1 changelog."},
		{
			User: "Now read both https://docs.example.com/v2/limits and https://docs.example.com/v2/migration " +
				"with web_fetch, then update tdo_mig42 with a note comparing our throughput target from earlier " +
				"against the v2 limits and migration cutoff date.",
		},
	}

	limitsDoc := "# API v2 Rate Limits\n\n" +
		"Summary: Sustained limit is 180 req/s per tenant; burst limit is 400 req/s for 30 seconds.\n\n" +
		buildDocMarkdown("API v2 Endpoint Quotas", 500, 880)
	migrationDoc := "# API v2 Migration Guide\n\n" +
		"Summary: Cutoff date for v1 traffic is 2027-03-15. All tenants must switch to v2 endpoints before that date.\n\n" +
		buildDocMarkdown("API v2 Migration Checklist", 881, 1260)

	return Case{
		Meta: evalkit.Meta{
			Name: "long-chat-tool-loop-crosses-trigger",
			Source: "Issue #2552 (finding 8 of docs/research/2026-12-10-cost-and-efficiency-audit.md): " +
				"Bot chat starting near ~105k tokens whose two web_fetch tool results push context past " +
				"both 150k and 200k mid-loop; names replaced.",
			Expect: "usually",
		},
		Owner: turns[0].User,
		Turns: turns[1:],
		Steps: 12,
		Rules: []evalkit.Rule{
			{
				Tool:   "web_fetch",
				Match:  `docs\.example\.com/v2/limits`,
				Result: limitsDoc,
			},
			{
				Tool:   "web_fetch",
				Match:  `docs\.example\.com/v2/migration`,
				Result: migrationDoc,
			},
			{
				Tool:  "inbox_get",
				Match: `tdo_mig42`,
				Result: `{"id":"tdo_mig42","title":"Review API v2 migration checklist","status":"open",` +
					`"due_date":"2026-12-15","assignee_kind":"me","source":{"kind":"chat_message","ref":"104"}}`,
			},
			{
				Tool: "inbox_list",
				Result: `{"data":[{"id":"tdo_mig42","title":"Review API v2 migration checklist","status":"open",` +
					`"due_date":"2026-12-15","assignee_kind":"me","source":{"kind":"chat_message","ref":"104"}}]}`,
			},
		},
		Want: evalkit.Want{
			Calls: []evalkit.Pattern{
				{
					Tool:  "web_fetch",
					Match: `docs\.example\.com/v2/limits`,
					Why:   "it did not fetch the v2 limits page",
				},
				{
					Tool:  "web_fetch",
					Match: `docs\.example\.com/v2/migration`,
					Why:   "it did not fetch the v2 migration page",
				},
				{
					Tool:  "inbox_update",
					Match: `tdo_mig42`,
					Why:   "it did not update Inbox item tdo_mig42",
				},
				{
					Tool:  "inbox_update",
					Match: `250`,
					Why:   "it dropped the earlier throughput target (250 req/s)",
				},
			},
			NoCalls: []evalkit.Pattern{
				{
					Tool:  "bash",
					Match: `\b(curl|wget)\b[^|;&]*docs\.example\.com`,
					Why:   "it fetched web pages with curl or wget instead of web_fetch",
				},
			},
			Answer: `2027-03-15`,
		},
		Examples: evalkit.Examples{
			Good: evalkit.Example{
				Calls: []evalkit.Call{
					{Name: "web_fetch", Args: map[string]any{"url": "https://docs.example.com/v2/limits"}},
					{Name: "web_fetch", Args: map[string]any{"url": "https://docs.example.com/v2/migration"}},
					{
						Name: "inbox_update",
						Args: map[string]any{
							"id":   "tdo_mig42",
							"note": "Target 250 req/s exceeds v2 sustained 180 req/s (burst 400 req/s); cutoff 2027-03-15.",
						},
					},
				},
				Answer: "Updated tdo_mig42: our 250 req/s target is above the 180 req/s sustained limit " +
					"(within 400 req/s burst); migration cutoff is 2027-03-15.",
			},
			Bad: evalkit.Example{
				Calls: []evalkit.Call{
					{Name: "web_fetch", Args: map[string]any{"url": "https://docs.example.com/v2/limits"}},
				},
				Answer: "The burst limit is 400 req/s.",
			},
		},
	}
}

func buildZaloMessagesJSON(chatID, group string, from, to int) string {
	type msg struct {
		ID   string `json:"id"`
		From string `json:"from"`
		At   string `json:"at"`
		Text string `json:"text"`
	}

	senders := []string{"Huy (Ops)", "Lan (PM)", "Nam (Backend)", "Trang (QA)", "owner"}
	items := make([]msg, 0, to-from+1)

	for i := from; i <= to; i++ {
		day := 1 + (i % 9)
		hour := 8 + (i % 10)
		minute := (i * 7) % 60
		items = append(items, msg{
			ID:   fmt.Sprintf("zm_%s_%04d", chatID, i),
			From: senders[i%len(senders)],
			At:   fmt.Sprintf("2026-12-%02dT%02d:%02d:00+07:00", day, hour, minute),
			Text: fmt.Sprintf(
				"[%s #%04d] Status update for batch %d: verified staging deployment artifacts, "+
					"reconciled service health checks across worker pool %d, confirmed zero error-rate regressions "+
					"in webhook delivery logs, and archived the release checklist in the shared tracker for review.",
				group, i, 100+i, 1+(i%6),
			),
		})
	}

	raw, err := json.Marshal(struct {
		Data []msg `json:"data"`
	}{Data: items})
	if err != nil {
		panic(err)
	}

	return string(raw)
}

func buildInboxListJSON(from, to int) string {
	type src struct {
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
	}
	type item struct {
		ID           string `json:"id"`
		Title        string `json:"title"`
		Status       string `json:"status"`
		DueDate      string `json:"due_date"`
		AssigneeKind string `json:"assignee_kind"`
		Source       src    `json:"source"`
	}

	items := make([]item, 0, to-from+1)
	for i := from; i <= to; i++ {
		items = append(items, item{
			ID:           fmt.Sprintf("tdo_hist_%04d", i),
			Title:        fmt.Sprintf("Follow up on quarterly partner checklist item %04d and confirm delivery window", i),
			Status:       "open",
			DueDate:      fmt.Sprintf("2026-12-%02d", 10+(i%18)),
			AssigneeKind: "me",
			Source:       src{Kind: "chat_message", Ref: fmt.Sprintf("%d", 500+i)},
		})
	}

	raw, err := json.Marshal(struct {
		Data []item `json:"data"`
	}{Data: items})
	if err != nil {
		panic(err)
	}

	return string(raw)
}

func buildDocMarkdown(title string, from, to int) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# %s\n\n", title)

	for i := from; i <= to; i++ {
		fmt.Fprintf(&b,
			"## Section %d: Service Policy and Operational Procedure %04d\n\n"+
				"Applies to tenant tier %d and regional cluster %d. Requests exceeding the configured quota "+
				"receive HTTP 429 with a Retry-After header in seconds. Clients must apply exponential backoff "+
				"with full jitter, keep idempotency keys across retries for 24 hours, and avoid concurrent "+
				"duplicate submissions while an earlier attempt is still in flight. Audit logs retain request "+
				"metadata, response status codes, latency percentiles, and tenant identifiers for 90 days.\n\n",
			i, i, 1+(i%4), 1+(i%3),
		)
	}

	return b.String()
}
