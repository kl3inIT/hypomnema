package listening

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
)

// X, TikTok, Threads, LinkedIn and Instagram through treg.to's free calls (issue #3058), with the one treg client of
// the control plane and its one key. From: last30days reads the same five through treg once its key is set and the
// owner accepted that his words leave (lib/treg.py), with a cap on the calls of a run (DEFAULT_CAPS), each field under
// the names its providers give it (_PRODUCT_FIELDS), an answer whose rows have none of them an error, and only a miss
// that every provider answered a clean zero (_posts_miss). What treg answers when a free call is refused or a route
// stops is its own code (superdesigndev/treg src/treg/application/call/sponsored.py and route.py).
//
// It is asked first in each source: it needs no account, so nothing of the owner's is at risk, and it reads the posts
// themselves, as YouTube's keyed API is asked before yt-dlp (youtube_api.go).

// BackendTreg reads a source through treg.to's free calls.
const BackendTreg = "treg"

const (
	tregHost = "treg.to"
	// tregFree is the suffix of the ids treg never charges for: an id without it is not sent.
	tregFree = ":free"
	// tregGap is how long after a call's end the next one starts: calls about 2 s apart met treg's concurrency refusal
	// and calls about 7 s apart did not (measured live, 2026-12-30).
	tregGap = 7 * time.Second
	// tregHourCalls and tregDayCalls are treg's limits of free calls over every tool in an hour, and of social ones in
	// a UTC day (issue #3058).
	tregHourCalls = 50
	tregDayCalls  = 200
	// MaxTregCalls is the most calls one search makes: two for each of the five sources, a fifth of the hour, and
	// with a 30 s timeout and tregGap each, about six minutes at worst, inside the tool's seven. The number is
	// inference; last30days caps a run's calls too (lib/treg.py DEFAULT_CAPS).
	MaxTregCalls = 10
	// tregTikTokLimit is the most videos asked: above it treg goes on to a second, slow provider (its catalog,
	// adapters.yaml), which its 30 s may not hold.
	tregTikTokLimit = 10
)

// Treg is the control plane's client of treg.to (treg.Client).
type Treg interface {
	Call(ctx context.Context, req treg.CallRequest) (treg.Answer, error)
}

var tregKey = &APIKey{
	Secret: treg.KeySecret,
	Get:    "https://treg.to",
	Adds: "Posts of X, TikTok, Threads, LinkedIn and Instagram without an account of yours, through treg.to's free " +
		"calls only, never a paid one: at most 50 an hour and 200 a day. The search words go to treg.to and its " +
		"providers. One key serves the five sources.",
}

// tregSource is how a source is asked and its rows read. A field is a list of paths in a row, the first that holds a
// value taken: treg's providers name the same thing differently.
type tregSource struct {
	id string
	// ask is the call for a request, its id aside.
	ask func(r Request) treg.CallRequest
	// rows is the field of the answer its posts are in; direct: the provider's own answer, without treg's envelope.
	rows   string
	direct bool

	text, author, date []string
	counts             map[string][]string
	// post is a row's address, id and author, dated by the id when it holds a date; false: the row has no address.
	post func(row tregRow, author string, now time.Time) (Item, bool)
}

var tregSources = map[string]tregSource{
	SourceX: {
		id: "treg.x.search.posts" + tregFree, rows: "posts",
		ask:  func(r Request) treg.CallRequest { return tregPost(map[string]any{"q": tregXQuery(r)}) },
		text: []string{"text"}, author: []string{"author", "authorUsername"}, date: []string{"created", "createdUtc"},
		counts: map[string][]string{
			"likes": {"likes", "likeCount"}, "reposts": {"reposts", "retweetCount"},
			"replies": {"replies", "replyCount"}, "quotes": {"quotes", "quoteCount"}, "views": {"views", "viewCount"},
		},
		post: func(row tregRow, author string, now time.Time) (Item, bool) {
			if id := row.text("id"); tregXHandle.MatchString(author) && tregDigits.MatchString(id) {
				return tregAt(xURL+"/"+author+"/status/"+id, now, xStatus)
			}

			return tregAt(row.text("url"), now, xStatus)
		},
	},
	SourceTikTok: {
		id: "treg.tiktok.search.videos" + tregFree, rows: "videos",
		ask: func(r Request) treg.CallRequest {
			return tregPost(map[string]any{"q": r.Query, "limit": tregTikTokLimit})
		},
		text:   []string{"description", "caption", "desc", "aweme_info.desc"},
		author: []string{"author.username", "author", "author.unique_id", "aweme_info.author.unique_id"},
		date:   []string{"created_at", "createdUtc", "create_time", "aweme_info.create_time"},
		counts: map[string][]string{
			"views":    {"stats.plays", "views", "statistics.play_count", "aweme_info.statistics.play_count"},
			"likes":    {"stats.likes", "likes", "statistics.digg_count", "aweme_info.statistics.digg_count"},
			"comments": {"stats.comments", "comments", "statistics.comment_count", "aweme_info.statistics.comment_count"},
			"shares":   {"stats.shares", "shares", "statistics.share_count", "aweme_info.statistics.share_count"},
			"saves":    {"stats.saves", "saves", "statistics.collect_count", "aweme_info.statistics.collect_count"},
		},
		post: func(row tregRow, author string, now time.Time) (Item, bool) {
			id := row.text("post_id", "id", "aweme_id", "aweme_info.aweme_id")
			if author != "" && tregDigits.MatchString(id) {
				return tregAt(tiktokURL+"/@"+author+"/video/"+id, now, tiktokPost)
			}

			return tregAt(row.text("url", "share_url", "aweme_info.share_url"), now, tiktokPost)
		},
	},
	SourceThreads: {
		id: "scrapecreators.v1-threads-search" + tregFree, rows: "posts", direct: true,
		ask: func(r Request) treg.CallRequest {
			q := map[string]string{"query": r.Query}
			if !r.From.IsZero() {
				q["start_date"], q["end_date"] = r.From.UTC().Format(time.DateOnly), r.To.UTC().Format(time.DateOnly)
			}

			return treg.CallRequest{Method: http.MethodGet, Query: q}
		},
		text: []string{"caption.text", "caption"}, author: []string{"user.username"}, date: []string{"taken_at"},
		counts: map[string][]string{
			"likes": {"like_count"}, "replies": {"text_post_app_info.direct_reply_count"},
			"reposts": {"text_post_app_info.repost_count"}, "quotes": {"text_post_app_info.quote_count"},
			"shares": {"text_post_app_info.reshare_count"},
		},
		post: func(row tregRow, author string, _ time.Time) (Item, bool) {
			ref, ok := threadsPost(row.text("url"))
			if !ok {
				ref, ok = threadsPost("https://www.threads.com/@" + author + "/post/" + row.text("code"))
			}

			return Item{NativeID: ref.id, URL: ref.url, Container: ref.container}, ok
		},
	},
	SourceLinkedIn: {
		id: "treg.linkedin.search.posts" + tregFree, rows: "posts",
		ask: func(r Request) treg.CallRequest {
			body := map[string]any{"q": r.Query}
			if posted := tregLinkedInPosted(r.From, r.To); posted != "" {
				body["date_posted"] = posted
			}

			return tregPost(body)
		},
		text: []string{"text"}, author: []string{"author_name"}, date: []string{"posted_at"},
		counts: map[string][]string{"reactions": {"reactions"}, "comments": {"comments"}},
		post: func(row tregRow, _ string, now time.Time) (Item, bool) {
			raw := row.text("url")
			if it, ok := tregAt(raw, now, linkedInPost); ok {
				return it, true
			}

			// A post's other addresses: by its URN, or a slug with letters outside linkedInPostPath's.
			u, err := url.Parse(raw)
			if err != nil || !linkedInSite.Owns(u.Hostname()) {
				return Item{}, false
			}

			m := tregLinkedInPost.FindStringSubmatch(u.Path)
			if m == nil {
				return Item{}, false
			}

			return Item{NativeID: "urn:li:activity:" + m[1], URL: "https://www.linkedin.com" + u.EscapedPath()}, true
		},
	},
	SourceInstagram: {
		id: "treg.instagram.search.reels" + tregFree, rows: "reels",
		ask:  func(r Request) treg.CallRequest { return tregPost(map[string]any{"q": r.Query}) },
		text: []string{"caption"}, author: []string{"username", "owner.username"},
		date: []string{"createdUtc", "taken_at"},
		counts: map[string][]string{
			"likes": {"likes", "like_count"}, "comments": {"comments", "comment_count"},
			"views": {"views", "video_view_count"}, "shares": {"reshares"},
		},
		post: func(row tregRow, _ string, _ time.Time) (Item, bool) {
			ref, ok := instagramPost(row.text("url"))
			if !ok {
				ref, ok = instagramPost("https://www.instagram.com/reel/" + row.text("shortcode") + "/")
			}

			return Item{NativeID: ref.id, URL: ref.url}, ok
		},
	},
}

// WithTreg is platforms with treg's backend first in each source it reads.
func WithTreg(platforms []Platform, client Treg) []Platform {
	out := slices.Clone(platforms)

	for i, p := range out {
		src, ok := tregSources[p.Name]
		if !ok {
			continue
		}

		b := Backend{
			Name: BackendTreg, Host: tregHost, Key: tregKey,
			Search: func(ctx context.Context, r Request) (Result, error) {
				ans, err := tregCall(ctx, client, src.id, src, r)
				if err != nil {
					return Result{}, err
				}

				return src.read(ans, r.now())
			},
		}
		out[i].Backends = append([]Backend{b}, p.Backends...)
		out[i].Adds = strings.TrimSpace(p.Adds + " With a treg.to key they are read through its free calls first: the " +
			"search words go to treg.to and its providers.")
	}

	return out
}

// tregCall makes one free call in its turn: one at a time over every source and search, tregGap apart, inside the
// search's share and the limits of the hour and the day (tregGate). An id that is not free is refused here, the only
// place this package calls treg.
func tregCall(ctx context.Context, c Treg, id string, src tregSource, r Request) (treg.Answer, error) {
	if !strings.HasSuffix(id, tregFree) {
		return treg.Answer{}, Fail(CodeBroken, "%s is not a %s id, so it is not called", id, tregFree)
	}

	if c == nil || r.treg == nil || src.ask == nil {
		return treg.Answer{}, Fail(CodeBroken, "treg cannot be called here")
	}

	// Looked at before the wait too: a search that may not call does not queue for a turn.
	if f := r.treg.blocked(r.now(), id, r.Run); f != nil {
		return treg.Answer{}, f
	}

	if r.Pace != nil {
		done, err := r.Pace(ctx, tregHost, tregGap)
		if err != nil {
			return treg.Answer{}, AsFailure(err)
		}
		defer done()
	}

	if ctx.Err() != nil {
		return treg.Answer{}, AsFailure(ctx.Err())
	}

	// The owner may have switched the source off while the call waited (runStream reads the switch again and answers off).
	if r.off != nil && r.off(ctx) {
		return treg.Answer{}, &SourceError{Code: CodeBroken, Detail: "the source was switched off", resting: true}
	}

	gen, f := r.treg.take(r.now(), id, r.Run)
	if f != nil {
		return treg.Answer{}, f
	}

	req := src.ask(r)
	req.Endpoint = id

	ans, err := c.Call(ctx, req)
	if err != nil {
		f := AsFailure(err)
		if errors.Is(err, treg.ErrInvalid) {
			f = Fail(CodeBroken, "%s", oneLine(err.Error()))
		}

		return treg.Answer{}, f
	}

	if f := r.treg.refusal(ans, id, gen, r.now()); f != nil {
		return treg.Answer{}, f
	}

	return ans, nil
}

func tregPost(body map[string]any) treg.CallRequest {
	raw, _ := json.Marshal(body) //nolint:errchkjson // Strings and an int.

	return treg.CallRequest{Method: http.MethodPost, Body: raw}
}

// tregLinkedInPosted is the date_posted that holds the window (treg's catalog, scrapecreators.extended.yaml), a year
// for one longer than a month; empty for none.
func tregLinkedInPosted(from, to time.Time) string {
	if from.IsZero() {
		return ""
	}

	switch days := to.Sub(from).Hours() / 24; {
	case days <= 1:
		return "last-day"
	case days <= 7:
		return "last-week"
	case days <= 31:
		return "last-month"
	default:
		return "last-year"
	}
}

var (
	// tregLinkedInPost is the path of a post, with its id.
	tregLinkedInPost = regexp.MustCompile(
		`^/(?:feed/update/urn:li:(?:activity|share|ugcPost):|posts/[^/]+[-_](?:activity|share|ugcPost)-)(\d+)(?:[-/]|$)`)

	tregLang    = regexp.MustCompile(`(?i)(^|[\s(-])lang:`)
	tregXHandle = regexp.MustCompile(`^[A-Za-z0-9_]{1,15}$`)
	tregDigits  = regexp.MustCompile(`^\d+$`)
	tregError   = regexp.MustCompile(`^[a-z_]{1,40}$`)
)

// tregXQuery is the search in X's operators: the plan's topic as a phrase where the search names it, its language, and
// the window, as this package's own X search asks it (xDateFilters). A bare name found 1 post on topic in 20, a quoted
// phrase with its language 20 in 20 (measured live, 2026-12-30).
func tregXQuery(r Request) string {
	q := xLanguage(tregPhrase(r.Query, r.planTopic), r.Language)

	return strings.TrimSpace(q + " " + xDateFilters(r.From, r.To))
}

// xLanguages are the codes X keeps for a language whose ISO 639 code is another: lang:id and lang:he answered only
// posts eleven weeks old, lang:in and lang:iw today's (measured live, 2026-12-30, PR #3074).
var xLanguages = map[string]string{"id": "in", "he": "iw"}

// xLanguage is a search of X kept to a language, unless it names one itself.
func xLanguage(query, language string) string {
	if language == "" || tregLang.MatchString(query) {
		return query
	}

	return query + " lang:" + cmp.Or(xLanguages[language], language)
}

// tregPhrase quotes topic, of two words or more, where query has it as whole words; a query already with a phrase is
// the caller's own and stays.
func tregPhrase(query, topic string) string {
	q := []rune(strings.Join(strings.Fields(query), " "))
	t := []rune(strings.Join(strings.Fields(topic), " "))

	if !slices.Contains(t, ' ') || strings.ContainsRune(string(q)+string(t), '"') {
		return string(q)
	}

	word := func(i int) bool {
		return i >= 0 && i < len(q) && (unicode.IsLetter(q[i]) || unicode.IsDigit(q[i]) || unicode.IsMark(q[i]))
	}

	for i := 0; i+len(t) <= len(q); i++ {
		end := i + len(t)
		if !word(i-1) && !word(end) && strings.EqualFold(string(q[i:end]), string(t)) {
			return string(q[:i]) + `"` + string(q[i:end]) + `"` + string(q[end:])
		}
	}

	return string(q)
}

// tregRow is one post of an answer.
type tregRow map[string]any

// at is the value at a path; ok says the row has the field, null or not.
func (row tregRow) at(path string) (any, bool) {
	var v any = map[string]any(row)

	for part := range strings.SplitSeq(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}

		if v, ok = m[part]; !ok {
			return nil, false
		}
	}

	return v, true
}

// text is the first of paths that holds words or a number.
func (row tregRow) text(paths ...string) string {
	for _, path := range paths {
		v, _ := row.at(path)

		switch v := v.(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case json.Number:
			return v.String()
		}
	}

	return ""
}

// blank says the row has one of the fields, empty: a video without a caption, not a field under another name.
func (row tregRow) blank(paths ...string) bool {
	return slices.ContainsFunc(paths, func(path string) bool {
		v, ok := row.at(path)
		s, isText := v.(string)

		return ok && (v == nil || isText && strings.TrimSpace(s) == "")
	})
}

func (row tregRow) count(paths ...string) (float64, bool) {
	n, err := strconv.ParseFloat(row.text(paths...), 64)

	return n, err == nil && n >= 0
}

// date is the first of paths that holds a time no more than two days ahead, as tiktokIDTime allows.
func (row tregRow) date(now time.Time, paths ...string) (time.Time, bool) {
	s := row.text(paths...)

	var at time.Time

	if n, err := strconv.ParseFloat(s, 64); err == nil {
		if n >= 1e11 { // Milliseconds.
			n /= 1000
		}

		at = time.Unix(int64(n), 0)
	} else {
		for _, layout := range []string{time.RFC3339, time.DateTime, time.DateOnly} {
			if at, err = time.Parse(layout, s); err == nil {
				break
			}
		}
	}

	// None of these sites is older than 2003 (linkedInTime).
	return at.UTC(), at.Year() >= 2003 && !at.After(now.Add(48*time.Hour))
}

// tregAt is a post from its address, read by the site's own parser.
func tregAt(raw string, now time.Time, parse func(*url.URL, time.Time) (Item, bool)) (Item, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return Item{}, false
	}

	return parse(u, now)
}

// tregEnvelope is what treg puts around the rows of a routed search (route.py): who served it, and what each provider
// it tried answered.
type tregEnvelope struct {
	Output map[string]json.RawMessage `json:"output"`
	Treg   struct {
		Outcome    string `json:"outcome"`
		Incomplete bool   `json:"incomplete"`
		Capped     bool   `json:"capped"`
		MaxHops    bool   `json:"stopped_at_max_hops"`
		Tried      []struct {
			Outcome string `json:"outcome"`
		} `json:"tried"`
	} `json:"_treg"`
}

// missed says every provider was asked and answered that it has nothing.
func (e tregEnvelope) missed() bool {
	t := e.Treg
	if t.Outcome != "miss" || t.Incomplete || t.Capped || t.MaxHops || len(t.Tried) == 0 {
		return false
	}

	for _, tried := range t.Tried {
		if tried.Outcome != "miss" {
			return false
		}
	}

	return true
}

// read is an answer's posts. No row at all is a clean zero only when every provider said so; rows that lack what a
// post needs are counted, and none that can be read is a failure, never zero posts.
func (src tregSource) read(ans treg.Answer, now time.Time) (Result, error) {
	res := Result{provider: ans.ServedBy}

	var (
		env   tregEnvelope
		found map[string]json.RawMessage
		rows  []json.RawMessage
		clean bool
		err   error
	)

	if src.direct {
		var ok bool

		res.provider, _, _ = strings.Cut(src.id, ".")
		err = json.Unmarshal([]byte(ans.Body), &found)
		told := json.Unmarshal(found["success"], &ok) == nil
		clean = told && ok

		if err == nil && told && !ok {
			f := Fail(CodeBroken, "treg's provider says its search failed")
			f.transient = true

			return res, f
		}
	} else {
		err = json.Unmarshal([]byte(ans.Body), &env)
		found, clean = env.Output, env.missed()
	}

	if err != nil {
		return res, Fail(CodeBroken, "treg's answer is not the JSON it documents")
	}

	list, listed := found[src.rows]
	if listed && json.Unmarshal(list, &rows) != nil || !listed && !clean || src.direct && rows == nil {
		return res, Fail(CodeBroken, "treg's answer has no list of %s", src.rows)
	}

	if len(rows) == 0 {
		if clean {
			return res, nil
		}

		f := Fail(CodeBroken, "treg found nothing, but not every provider it can ask answered so")
		f.transient = true

		return res, f
	}

	blank, unread := 0, 0

	for _, raw := range rows {
		it, wordless, ok := src.item(raw, now)

		switch {
		case ok:
			res.Items = append(res.Items, it)
		case wordless:
			blank++
		default:
			unread++
		}
	}

	if blank > 0 {
		res.Detail = fmt.Sprintf("%d of %d rows have no words", blank, len(rows))
	}

	if len(res.Items) == 0 {
		return res, Fail(CodeBroken, "%d of %d rows have no text, address or date this backend can read", blank+unread,
			len(rows))
	}

	if unread > 0 {
		res.Failed = Fail(CodeBroken, "%d of %d rows have no text, address or date this backend can read", unread,
			len(rows))
		res.Failed.own = true
	}

	return res, nil
}

// item is a row as a post; wordless: its text is there and empty.
func (src tregSource) item(raw json.RawMessage, now time.Time) (it Item, wordless, ok bool) {
	var row tregRow

	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()

	if d.Decode(&row) != nil {
		return Item{}, false, false
	}

	author := strings.TrimPrefix(row.text(src.author...), "@")

	it, ok = src.post(row, author, now)
	if !ok {
		return Item{}, false, false
	}

	if at, dated := row.date(now, src.date...); dated {
		it.PublishedAt = &at
	}

	it.Text = row.text(src.text...)
	if it.PublishedAt == nil || it.Text == "" {
		return Item{}, it.PublishedAt != nil && row.blank(src.text...), false
	}

	if author != "" {
		it.Author = author
	}

	it.Evidence = EvidenceDirectPost
	it.Engagement = map[string]float64{}

	hidden, _ := row.at("countsHidden")

	for name, paths := range src.counts {
		if n, ok := row.count(paths...); ok && (name != "likes" || hidden != true) {
			it.Engagement[name] = n
		}
	}

	return it, false, true
}
