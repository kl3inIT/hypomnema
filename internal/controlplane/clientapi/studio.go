package clientapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videos"
	"github.com/kl3inIT/hypomnema/internal/shared/devicetool"
)

// The Studio (issue #818, row 12): one owner listing of the takes and the
// videos, as Cap's My Caps lists a user's recordings a page at a time
// (apps/web/app/(org)/dashboard/caps/caps-page-data.tsx; layout learned,
// nothing copied, Cap being AGPLv3). The order is stable, (created_at desc,
// id, kind), the filters and the search are applied before the page is cut,
// and a page goes on after the last item of the page before, as the Runs'
// cursor does (convert.go), so an item made between two pages is not read
// twice and none is skipped. The takes and videos are few (an owner's), and
// read whole at each page, as GET /takes and GET /videos read them. The
// videos generated from a prompt (issue #2474, row 7), which Bots ask for,
// are paged by their own index from the cursor instead (studioGenerated).

const (
	studioLimit    = 50
	studioMaxLimit = 100
)

// The state groups the Studio filters by.
const (
	groupInProgress = "in_progress"
	groupReview     = "review"
	groupApproved   = "approved"
	groupFailed     = "failed"
)

// studioItem is a take or a video as the Studio lists it.
type studioItem struct {
	openapi.StudioItem
	// group is the state's group; empty for an available take, which is in none.
	group string
}

// takeGroup is a take's state group: filmed, paused, finishing or uploading is in progress; failed is failed.
func takeGroup(state string) string {
	switch state {
	case devicetool.TakeAvailable:
		return ""
	case devicetool.TakeFailed:
		return groupFailed
	default:
		return groupInProgress
	}
}

// revisionGroup is a revision's state group.
func revisionGroup(state string) string {
	switch {
	case videos.Making(state):
		return groupInProgress
	case state == videos.Review:
		return groupReview
	case state == videos.Approved:
		return groupApproved
	default:
		return groupFailed
	}
}

// generatedGroup is a generated video's state group: queued or running is in progress; failed is failed; one made is
// in none, as an available take is.
func generatedGroup(state string) string {
	switch state {
	case videogen.Queued, videogen.Running:
		return groupInProgress
	case videogen.Failed:
		return groupFailed
	default:
		return ""
	}
}

// generatedItem is a generated video as the Studio lists it: its prompt as its title, the Bot that asked by its name.
func generatedItem(j videogen.Job, botNames map[string]string) studioItem {
	item := studioItem{
		StudioItem: openapi.StudioItem{
			Kind: openapi.StudioItemKindGenerated, Id: j.ID, Title: j.Prompt, Bot: cmp.Or(botNames[j.By], j.By),
			CreatedAt: j.CreatedAt.UTC(), LengthMs: int64(j.Duration) * 1000, State: j.State, Model: ptr(j.Model),
		},
		group: generatedGroup(j.State),
	}

	if j.CompletionTokens > 0 {
		item.Tokens = ptr(j.CompletionTokens)
	}

	if j.State == videogen.Succeeded && j.Thumbnail {
		item.Thumbnail = ptr("/api/v1/video/generations/" + url.PathEscape(j.ID) + "/thumbnail.jpg")
	}

	if j.State == videogen.Failed && j.Error != "" {
		item.Error = ptr(j.Error)
	}

	return item
}

// madeState says whether a revision in a state has its files.
func madeState(state string) bool {
	return state == videos.Review || state == videos.Approved || state == videos.ChangesRequested
}

// studioItems are the takes and videos as the Studio lists them, in no order.
func studioItems(takes []devicetool.Take, vids []videos.Video) []studioItem {
	out := make([]studioItem, 0, len(takes)+len(vids))
	filmedBy := make(map[string]string, len(takes))
	filmedIn := make(map[string]openapi.StudioItemSource, len(takes))

	for _, t := range takes {
		bot := cmp.Or(t.AgentName, t.Agent)
		filmedBy[t.ID] = bot
		source := openapi.StudioItemSource(sourceOf(t))
		filmedIn[t.ID] = source

		item := studioItem{
			StudioItem: openapi.StudioItem{
				Kind: openapi.StudioItemKindTake, Id: t.ID, Title: t.Title, Bot: bot, CreatedAt: t.StartedAt.UTC(),
				LengthMs: t.DurationMs, State: t.State, Source: &source,
			},
			group: takeGroup(t.State),
		}

		if t.State == devicetool.TakeAvailable {
			item.Thumbnail = ptr("/api/v1/takes/" + url.PathEscape(t.ID) + "/thumbnail.jpg")
		}

		out = append(out, item)
	}

	for _, v := range vids {
		if len(v.Revisions) == 0 {
			continue
		}

		latest := v.Latest()
		item := studioItem{
			StudioItem: openapi.StudioItem{
				Kind: openapi.StudioItemKindVideo, Id: v.ID, Title: v.Title,
				Bot: cmp.Or(filmedBy[v.Take], v.MadeByName), CreatedAt: v.CreatedAt.UTC(), LengthMs: latest.LengthMs,
				State: latest.State, Take: ptr(v.Take), Rev: ptr(latest.Rev),
			},
			group: revisionGroup(latest.State),
		}

		if source, ok := filmedIn[v.Take]; ok {
			item.Source = &source
		}

		// The first frame of its latest made revision.
		for _, r := range slices.Backward(v.Revisions) {
			if madeState(r.State) {
				item.Thumbnail = ptr(fmt.Sprintf("/api/v1/videos/%s/revisions/%d/thumbnail.jpg", url.PathEscape(v.ID),
					r.Rev))

				break
			}
		}

		out = append(out, item)
	}

	return out
}

// studioCursor is where a page of the Studio goes on from: the last item's
// creation time in Unix milliseconds, its id and its kind.
type studioCursor struct {
	at   int64
	id   string
	kind string
}

func (c studioCursor) String() string { return strconv.FormatInt(c.at, 10) + "." + c.id + "." + c.kind }

func cursorOf(item openapi.StudioItem) studioCursor {
	return studioCursor{at: item.CreatedAt.UnixMilli(), id: item.Id, kind: string(item.Kind)}
}

func parseStudioCursor(s string) (studioCursor, error) {
	parts := strings.Split(s, ".")

	at, err := strconv.ParseInt(parts[0], 10, 64)
	if len(parts) != 3 || err != nil || parts[1] == "" || parts[2] == "" {
		return studioCursor{}, fmt.Errorf("%w: cursor %q is not one this API gave", orchestration.ErrInvalid, s)
	}

	return studioCursor{at: at, id: parts[1], kind: parts[2]}, nil
}

// compareStudio orders the Studio: the newest first, then by id, then by kind.
func compareStudio(a, b studioCursor) int {
	return cmp.Or(cmp.Compare(b.at, a.at), cmp.Compare(a.id, b.id), cmp.Compare(a.kind, b.kind))
}

// studioFilter is what a page of the Studio is asked for.
type studioFilter struct {
	kind  string
	group string
	q     string
	after *studioCursor
	limit int
}

// keeps says whether an item is on a page the filter asks for: of its kind, in its state group, holding its words, and
// after its cursor.
func (f studioFilter) keeps(it studioItem) bool {
	q := strings.ToLower(strings.TrimSpace(f.q))

	switch {
	case f.kind != "" && string(it.Kind) != f.kind:
	case f.group != "" && it.group != f.group:
	case q != "" && !strings.Contains(strings.ToLower(it.Title), q) && !strings.Contains(strings.ToLower(it.Bot), q):
	case f.after != nil && compareStudio(cursorOf(it.StudioItem), *f.after) <= 0:
	default:
		return true
	}

	return false
}

// pageLimit is how many items a page holds.
func (f studioFilter) pageLimit() int {
	if f.limit <= 0 {
		return studioLimit
	}

	return min(f.limit, studioMaxLimit)
}

// studioPage is one page of the items: filtered and searched, put in order,
// then cut after the cursor. next is set when more items follow.
func studioPage(items []studioItem, f studioFilter) ([]openapi.StudioItem, *studioCursor) {
	kept := make([]studioItem, 0, len(items))

	for _, it := range items {
		if f.keeps(it) {
			kept = append(kept, it)
		}
	}

	slices.SortFunc(kept, func(a, b studioItem) int {
		return compareStudio(cursorOf(a.StudioItem), cursorOf(b.StudioItem))
	})

	limit := f.pageLimit()

	var next *studioCursor

	if len(kept) > limit {
		kept = kept[:limit]
		c := cursorOf(kept[limit-1].StudioItem)
		next = &c
	}

	out := make([]openapi.StudioItem, 0, len(kept))
	for _, it := range kept {
		out = append(out, it.StudioItem)
	}

	return out, next
}

// studioGenerated are the generated videos a page of the Studio may hold: read from the cursor on, a page of the
// List at a time in the Studio's own order, until more match the filter than the page holds or none is left. The
// page is then cut from them and the takes and videos, as from those alone.
func (s *Server) studioGenerated(ctx context.Context, f studioFilter) ([]studioItem, error) {
	if s.videoGen == nil || (f.kind != "" && f.kind != string(openapi.StudioItemKindGenerated)) {
		return nil, nil
	}

	bots, err := s.svc.ListBots(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the Bots' names: %w", err)
	}

	names := make(map[string]string, len(bots))
	for _, b := range bots {
		names[b.ID] = b.Name
	}

	limit := f.pageLimit()

	var after *videogen.Cursor
	if f.after != nil {
		after = &videogen.Cursor{CreatedAt: time.UnixMilli(f.after.at), ID: f.after.id}
	}

	var out []studioItem

	for {
		jobs, err := s.videoGen.List(ctx, after, limit+1)
		if err != nil {
			return nil, videoGenerationError(err)
		}

		for _, j := range jobs {
			if it := generatedItem(j, names); f.keeps(it) {
				out = append(out, it)
			}
		}

		if len(out) > limit || len(jobs) <= limit {
			return out, nil
		}

		last := jobs[len(jobs)-1]
		after = &videogen.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
}

// ListStudioItems lists a page of the takes, the videos and the generated videos.
func (s *Server) ListStudioItems(ctx context.Context, req openapi.ListStudioItemsRequestObject,
) (openapi.ListStudioItemsResponseObject, error) {
	if s.takes == nil {
		return nil, errNoTakes
	}

	f := studioFilter{q: val(req.Params.Q), limit: val(req.Params.Limit)}
	if req.Params.Kind != nil {
		f.kind = string(*req.Params.Kind)
	}

	if req.Params.State != nil {
		f.group = string(*req.Params.State)
	}

	if req.Params.Cursor != nil {
		c, err := parseStudioCursor(*req.Params.Cursor)
		if err != nil {
			return nil, err
		}

		f.after = &c
	}

	var vids []videos.Video

	if s.videos != nil {
		var err error
		if vids, err = s.videos.List(ctx); err != nil {
			return nil, videoError(err)
		}
	}

	generated, err := s.studioGenerated(ctx, f)
	if err != nil {
		return nil, err
	}

	data, next := studioPage(append(studioItems(s.takes.List(), vids), generated...), f)

	out := openapi.ListStudioItems200JSONResponse{Data: data}
	if next != nil {
		out.NextCursor = ptr(next.String())
	}

	return out, nil
}

// ReadTakeThumbnail serves an available take's first frame.
func (s *Server) ReadTakeThumbnail(ctx context.Context, req openapi.ReadTakeThumbnailRequestObject,
) (openapi.ReadTakeThumbnailResponseObject, error) {
	if _, err := s.takeOrNotFound(req.TakeId); err != nil {
		return nil, err
	}

	path, err := s.takes.Thumbnail(ctx, req.TakeId)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		// The videos' ffmpeg is not installed yet.
		if errors.Is(err, videos.ErrUnavailable) {
			return nil, fmt.Errorf("%w: %w", orchestration.ErrUnavailable, err)
		}

		return nil, fmt.Errorf("%w: the first frame of take %s: %w", orchestration.ErrNotFound, req.TakeId, err)
	}

	return takeThumbnail{path: path}, nil
}

type takeThumbnail struct{ path string }

func (t takeThumbnail) VisitReadTakeThumbnailResponse(w http.ResponseWriter) error {
	return serveFile(w, t.path, "", "image/jpeg", "")
}
