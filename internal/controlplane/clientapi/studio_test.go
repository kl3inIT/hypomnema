package clientapi

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videos"
	"github.com/kl3inIT/hypomnema/internal/shared/devicetool"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// studioTakes stands for the takes: a list a test changes between pages.
type studioTakes struct {
	mu   sync.Mutex
	list []devicetool.Take
}

func (s *studioTakes) List() []devicetool.Take {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]devicetool.Take(nil), s.list...)
}

func (s *studioTakes) add(t devicetool.Take) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.list = append(s.list, t)
}

func (s *studioTakes) Get(id string) (devicetool.Take, error) {
	for _, t := range s.List() {
		if t.ID == id {
			return t, nil
		}
	}

	return devicetool.Take{}, fmt.Errorf("no take %s", id)
}

func (*studioTakes) File(string, string) (string, error)  { return "", fmt.Errorf("no file") }
func (*studioTakes) Delete(context.Context, string) error { return nil }
func (*studioTakes) Thumbnail(context.Context, string) (string, error) {
	return "", videos.ErrUnavailable
}

// studioVideos stands for the videos: only List is read by the Studio.
type studioVideos struct {
	Videos
	list []videos.Video
}

func (v *studioVideos) List(context.Context) ([]videos.Video, error) { return v.list, nil }

var studioStart = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)

func studioTake(n int, state, title, agent string) devicetool.Take {
	return devicetool.Take{
		ID: fmt.Sprintf("tk_%016x", n), Title: title, Agent: "d-" + agent, AgentName: agent,
		StartedAt: studioStart.Add(time.Duration(n) * time.Minute), State: state, DurationMs: int64(n) * 1000,
	}
}

func studioWorld(t *testing.T) (*world, *studioTakes, *studioVideos, *openapi.ClientWithResponses) {
	t.Helper()

	w := newWorld(t)
	tk := &studioTakes{}
	vs := &studioVideos{}
	w.srv.WithTakes(tk).WithVideos(vs)
	owner, _ := w.token("owner", bearertoken.Owner)

	return w, tk, vs, owner
}

func studioList(t *testing.T, c *openapi.ClientWithResponses, p openapi.ListStudioItemsParams,
) openapi.StudioItemList {
	t.Helper()

	resp, err := c.ListStudioItemsWithResponse(t.Context(), &p)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode(), string(resp.Body))

	return *resp.JSON200
}

func ids(items []openapi.StudioItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Id)
	}

	return out
}

// Scenario: the owner pages through the Studio two items at a time while
// agents film: a take made between two pages is not read again, nor does it
// push an item read before onto the next page; every item is read once, in
// the order (created_at desc, id, kind), and two items made in the same
// millisecond keep their order by id.
func TestTheStudioPagesStablyWhileItemsAreAdded(t *testing.T) {
	t.Parallel()

	_, tk, _, owner := studioWorld(t)

	for n := 1; n <= 5; n++ {
		tk.add(studioTake(n, devicetool.TakeAvailable, fmt.Sprintf("take %d", n), "bot"))
	}

	// Two takes in one millisecond: the id orders them.
	same := studioTake(3, devicetool.TakeAvailable, "same time", "bot")
	same.ID = "tk_00000000000000a3"
	tk.add(same)

	first := studioList(t, owner, openapi.ListStudioItemsParams{Limit: ptr(2)})
	assert.Equal(t, []string{"tk_0000000000000005", "tk_0000000000000004"}, ids(first.Data))
	require.NotNil(t, first.NextCursor)

	// A newer take arrives between the pages.
	tk.add(studioTake(9, devicetool.TakeRecording, "filmed now", "bot"))

	second := studioList(t, owner, openapi.ListStudioItemsParams{Limit: ptr(2), Cursor: first.NextCursor})
	assert.Equal(t, []string{"tk_0000000000000003", "tk_00000000000000a3"}, ids(second.Data))
	require.NotNil(t, second.NextCursor)

	third := studioList(t, owner, openapi.ListStudioItemsParams{Limit: ptr(2), Cursor: second.NextCursor})
	assert.Equal(t, []string{"tk_0000000000000002", "tk_0000000000000001"}, ids(third.Data))
	assert.Nil(t, third.NextCursor, "the last page says no more follow")

	// A fresh first page has the new take on top.
	again := studioList(t, owner, openapi.ListStudioItemsParams{Limit: ptr(2)})
	assert.Equal(t, "tk_0000000000000009", again.Data[0].Id)

	resp, err := owner.ListStudioItemsWithResponse(t.Context(),
		&openapi.ListStudioItemsParams{Cursor: ptr("not-a-cursor")})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode(), "a cursor this API did not give")
}

// Scenario: the Studio lists takes and videos together. A video's state,
// length and thumbnail are its latest revision's (its first frame from the
// latest made one), its Bot the agent that filmed its take. The kind, the
// state group and the search (title or Bot, in any case) are applied before
// the page is cut: a page of one still finds the one match among many.
func TestTheStudioFiltersAndSearchesBeforePaging(t *testing.T) {
	t.Parallel()

	_, tk, vs, owner := studioWorld(t)

	tk.add(studioTake(1, devicetool.TakeAvailable, "Đăng nhập", "Atlas"))
	tk.add(studioTake(2, devicetool.TakePaused, "Thanh toán", "Atlas"))
	tk.add(studioTake(3, devicetool.TakeFailed, "Checkout", "Nova"))

	for n := 4; n <= 8; n++ {
		tk.add(studioTake(n, devicetool.TakeUploading, fmt.Sprintf("other %d", n), "Nova"))
	}

	rev := func(n int, state string, length int64) videos.Revision {
		return videos.Revision{Rev: n, State: state, LengthMs: length}
	}
	vs.list = []videos.Video{
		{
			ID: "vid_review", Take: "tk_0000000000000001", Title: "Đăng nhập", MadeByName: "owner",
			CreatedAt: studioStart.Add(20 * time.Minute),
			Revisions: []videos.Revision{rev(1, videos.ChangesRequested, 9000), rev(2, videos.Review, 8000)},
		},
		{
			ID: "vid_making", Take: "tk_0000000000000001", Title: "Bản khác", MadeByName: "owner",
			CreatedAt: studioStart.Add(21 * time.Minute),
			Revisions: []videos.Revision{rev(1, videos.Approved, 7000), rev(2, videos.Composing, 0)},
		},
		{
			ID: "vid_new", Take: "tk_00000000000000ee", Title: "Gone take", MadeByName: "worker 7",
			CreatedAt: studioStart.Add(22 * time.Minute), Revisions: []videos.Revision{rev(1, videos.Queued, 0)},
		},
	}

	all := studioList(t, owner, openapi.ListStudioItemsParams{})
	require.Len(t, all.Data, 11)
	assert.Equal(t, []string{"vid_new", "vid_making", "vid_review"}, ids(all.Data[:3]))

	making := all.Data[1]
	assert.Equal(t, openapi.StudioItemKindVideo, making.Kind)
	assert.Equal(t, "composing", making.State)
	assert.Equal(t, "Atlas", making.Bot, "the agent that filmed its take")
	assert.Equal(t, ptr(2), making.Rev)
	assert.Equal(t, ptr("tk_0000000000000001"), making.Take)
	assert.Equal(t, ptr("/api/v1/videos/vid_making/revisions/1/thumbnail.jpg"), making.Thumbnail,
		"the latest made revision's first frame")
	assert.Equal(t, "worker 7", all.Data[0].Bot, "who asked, when its take is gone")
	assert.Nil(t, all.Data[0].Thumbnail, "nothing made yet")
	assert.Equal(t, int64(8000), all.Data[2].LengthMs)

	byID := map[string]openapi.StudioItem{}
	for _, it := range all.Data {
		byID[it.Id] = it
	}

	assert.Equal(t, ptr("/api/v1/takes/tk_0000000000000001/thumbnail.jpg"), byID["tk_0000000000000001"].Thumbnail)
	assert.Nil(t, byID["tk_0000000000000002"].Thumbnail, "a take being filmed has a placeholder")

	type params = openapi.ListStudioItemsParams

	const (
		takes    = openapi.ListStudioItemsParamsKindTake
		vids     = openapi.ListStudioItemsParamsKindVideo
		inProg   = openapi.ListStudioItemsParamsStateInProgress
		review   = openapi.ListStudioItemsParamsStateReview
		approved = openapi.ListStudioItemsParamsStateApproved
		failed   = openapi.ListStudioItemsParamsStateFailed
	)

	cases := []struct {
		name string
		p    params
		want []string
	}{
		{"videos", params{Kind: ptr(vids)}, []string{"vid_new", "vid_making", "vid_review"}},
		{"in progress", params{State: ptr(inProg), Limit: ptr(3)},
			[]string{"vid_new", "vid_making", "tk_0000000000000008"}},
		{"awaiting review", params{State: ptr(review)}, []string{"vid_review"}},
		{"approved", params{State: ptr(approved)}, nil},
		{"failed", params{State: ptr(failed)}, []string{"tk_0000000000000003"}},
		{"takes in progress", params{Kind: ptr(takes), State: ptr(inProg), Limit: ptr(1)},
			[]string{"tk_0000000000000008"}},
		{"title, any case", params{Q: ptr("THANH"), Limit: ptr(1)}, []string{"tk_0000000000000002"}},
		{"bot", params{Q: ptr("atlas"), Kind: ptr(takes)}, []string{"tk_0000000000000002", "tk_0000000000000001"}},
		{"diacritics", params{Q: ptr("đăng")}, []string{"vid_review", "tk_0000000000000001"}},
	}

	for _, c := range cases {
		got := studioList(t, owner, c.p)
		assert.Equal(t, c.want, nilIfEmpty(ids(got.Data)), c.name)
	}

	// The match past the first page of a search is still found: the search is made before the page is cut.
	one := studioList(t, owner, openapi.ListStudioItemsParams{Q: ptr("checkout"), Limit: ptr(1)})
	assert.Equal(t, []string{"tk_0000000000000003"}, ids(one.Data))
	assert.Nil(t, one.NextCursor)
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}

	return s
}

// generatedRow is a generated video's row as the poller leaves it (videogen, migration 00285).
type generatedRow struct {
	id, state, prompt, by, err string
	at                         time.Time
	seconds                    int
	thumbnail                  bool
}

func (w *world) seedGenerated(rows ...generatedRow) {
	w.t.Helper()

	for _, r := range rows {
		thumb := 0
		if r.thumbnail {
			thumb = 1
		}

		w.exec(fmt.Sprintf(`INSERT INTO video_generations (id, state, provider, model, prompt, task_id, key_name,
			requested_by, expires_at, error, duration_s, thumbnail, created_at, updated_at)
			VALUES (%q, %q, 'seedance', 'ep-20261026142005-2gr72', %q, 'cgt-%s', 'video-seedance', %q, %d, %q, %d, %d,
			%d, %d)`, r.id, r.state, r.prompt, r.id, r.by, r.at.Add(48*time.Hour).UnixMilli(), r.err, r.seconds, thumb,
			r.at.UnixMilli(), r.at.UnixMilli()))
	}
}

// withGenerated wires the generated videos of the world's database into the Studio.
func (w *world) withGenerated() {
	w.t.Helper()

	db, err := sqlitetest.Open(w.t.Context(), sqlite.Config{Path: w.dbPath})
	require.NoError(w.t, err)
	w.t.Cleanup(func() { _ = db.Close() })

	gen, err := videogen.New(videogen.Config{DB: db, Dir: filepath.Join(w.t.TempDir(), "generated-videos")})
	require.NoError(w.t, err)
	w.srv.WithVideoGeneration(gen, nil)
}

// Scenario: issue #2474, row 7: the Studio lists the generated videos as a third kind beside the takes and videos,
// whoever asked for each, the owner or a Bot, in its state: a video made has its first frame, its length and its
// model; one queued or running is in progress; one failed says why. The order is the Studio's across the kinds, a
// page of one item goes on across them without reading one twice, though one is asked for between two pages; the
// kind, the state groups and the search (the prompt, or the Bot by its name) are applied before the page is cut.
// Only the owner sees the Studio, as for the takes and videos (policy.go, ListStudioItems): a Bot's token and a
// coordinator's are refused.
func TestTheStudioListsTheGeneratedVideos(t *testing.T) {
	t.Parallel()

	w, tk, _, owner := studioWorld(t)
	w.withGenerated()

	main, err := w.svc.GetBot(t.Context(), orchestration.DefaultBotID)
	require.NoError(t, err)

	at := func(n int) time.Time { return studioStart.Add(time.Duration(n) * time.Minute) }

	tk.add(studioTake(1, devicetool.TakeAvailable, "Đăng nhập", "Atlas"))
	tk.add(studioTake(3, devicetool.TakeAvailable, "Thanh toán", "Atlas"))
	w.seedGenerated(
		generatedRow{id: "vgen_made", state: "succeeded", prompt: "Một con mèo lướt sóng", by: main.ID, at: at(2),
			seconds: 5, thumbnail: true},
		// Asked in the same millisecond as take 3: the id orders them, across the kinds.
		generatedRow{id: "vgen_running", state: "running", prompt: "A drone over Hạ Long", by: "owner", at: at(3)},
		generatedRow{id: "vgen_queued", state: "queued", prompt: "A red kite", by: "bot_gone", at: at(4)},
		generatedRow{id: "vgen_failed", state: "failed", prompt: "A crowd", by: main.ID, at: at(5),
			err: "OutputVideoSensitiveContentDetected: the video may contain sensitive content"},
	)

	all := studioList(t, owner, openapi.ListStudioItemsParams{})
	require.Equal(t, []string{"vgen_failed", "vgen_queued", "tk_0000000000000003", "vgen_running", "vgen_made",
		"tk_0000000000000001"}, ids(all.Data))

	byID := map[string]openapi.StudioItem{}
	for _, it := range all.Data {
		byID[it.Id] = it
	}

	made := byID["vgen_made"]
	assert.Equal(t, openapi.StudioItemKindGenerated, made.Kind)
	assert.Equal(t, "Một con mèo lướt sóng", made.Title, "a generated video's title is its prompt")
	assert.Equal(t, main.Name, made.Bot, "the Bot that asked, by its name")
	assert.Equal(t, "succeeded", made.State)
	assert.Equal(t, int64(5000), made.LengthMs)
	assert.Equal(t, ptr("ep-20261026142005-2gr72"), made.Model)
	assert.Equal(t, ptr("/api/v1/video/generations/vgen_made/thumbnail.jpg"), made.Thumbnail)
	assert.Equal(t, at(2), made.CreatedAt)
	assert.Nil(t, made.Error)

	assert.Equal(t, "owner", byID["vgen_running"].Bot)
	assert.Equal(t, "bot_gone", byID["vgen_queued"].Bot, "a Bot deleted since is named by its id")
	assert.Nil(t, byID["vgen_queued"].Thumbnail, "nothing made yet")
	assert.Equal(t, int64(0), byID["vgen_queued"].LengthMs)
	assert.Equal(t, ptr("OutputVideoSensitiveContentDetected: the video may contain sensitive content"),
		byID["vgen_failed"].Error)

	// A page of one goes on across the kinds; one asked for between two pages is not read.
	var paged []string

	var cursor *string
	for range 10 {
		page := studioList(t, owner, openapi.ListStudioItemsParams{Limit: ptr(1), Cursor: cursor})
		paged = append(paged, ids(page.Data)...)

		if len(paged) == 2 {
			w.seedGenerated(generatedRow{id: "vgen_later", state: "queued", prompt: "later", by: "owner", at: at(9)})
		}

		if page.NextCursor == nil {
			break
		}

		cursor = page.NextCursor
	}

	assert.Equal(t, ids(all.Data), paged)

	type params = openapi.ListStudioItemsParams

	generated := openapi.ListStudioItemsParamsKindGenerated

	cases := []struct {
		name string
		p    params
		want []string
	}{
		{"generated", params{Kind: ptr(generated)},
			[]string{"vgen_later", "vgen_failed", "vgen_queued", "vgen_running", "vgen_made"}},
		{"generated, a page of two", params{Kind: ptr(generated), Limit: ptr(2)}, []string{"vgen_later", "vgen_failed"}},
		{"in progress", params{State: ptr(openapi.ListStudioItemsParamsStateInProgress)},
			[]string{"vgen_later", "vgen_queued", "vgen_running"}},
		{"failed", params{State: ptr(openapi.ListStudioItemsParamsStateFailed)}, []string{"vgen_failed"}},
		{"the prompt, any case", params{Q: ptr("HẠ LONG"), Limit: ptr(1)}, []string{"vgen_running"}},
		{"the Bot by its name", params{Q: ptr(main.Name), Kind: ptr(generated)}, []string{"vgen_failed", "vgen_made"}},
		{"takes", params{Kind: ptr(openapi.ListStudioItemsParamsKindTake)},
			[]string{"tk_0000000000000003", "tk_0000000000000001"}},
	}

	for _, c := range cases {
		got := studioList(t, owner, c.p)
		assert.Equal(t, c.want, nilIfEmpty(ids(got.Data)), c.name)
	}

	// The match past many pages of generated videos is still found.
	one := studioList(t, owner, openapi.ListStudioItemsParams{Q: ptr("mèo"), Limit: ptr(1)})
	assert.Equal(t, []string{"vgen_made"}, ids(one.Data))
	assert.Nil(t, one.NextCursor)

	chat, err := w.svc.CreateChat(t.Context(), "", "")
	require.NoError(t, err)

	_, _ = w.token("pi-coordinator", bearertoken.Coordinator)
	bot := w.piToken("pi-coordinator", chat.ID, orchestration.DefaultBotID)
	coordinator, _ := w.token("laptop", bearertoken.Coordinator)

	for name, c := range map[string]*openapi.ClientWithResponses{"a Bot": bot, "a coordinator": coordinator} {
		resp, err := c.ListStudioItemsWithResponse(t.Context(), &openapi.ListStudioItemsParams{})
		require.NoError(t, err)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode(), name)
	}
}

// Scenario (issue #2489): GetVideoGeneration answers the Bot's name in requested_by, as the Studio list does,
// and falls back to the stored caller for non-Bot callers or Bots deleted since.
func TestGetVideoGenerationResolvesBotName(t *testing.T) {
	t.Parallel()

	w, _, _, owner := studioWorld(t)
	w.withGenerated()

	main, err := w.svc.GetBot(t.Context(), orchestration.DefaultBotID)
	require.NoError(t, err)

	botID := "vgen_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	ownerID := "vgen_bbbbbbbbbbbbbbbbbbbbbbbbbb"
	goneID := "vgen_cccccccccccccccccccccccccc"

	w.seedGenerated(
		generatedRow{id: botID, state: "succeeded", prompt: "A cat surfing", by: main.ID, at: studioStart},
		generatedRow{id: ownerID, state: "running", prompt: "A drone", by: "owner", at: studioStart},
		generatedRow{id: goneID, state: "queued", prompt: "A kite", by: "bot_gone", at: studioStart},
	)

	for _, tc := range []struct {
		id, wantBy string
	}{
		{botID, main.Name},
		{ownerID, "owner"},
		{goneID, "bot_gone"},
	} {
		resp, err := owner.GetVideoGenerationWithResponse(t.Context(), tc.id)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode(), tc.id)
		require.NotNil(t, resp.JSON200)
		assert.Equal(t, tc.wantBy, resp.JSON200.RequestedBy, tc.id)
	}
}

// Scenario: issue #2505, rows 1 to 3: the providers answer what their model takes and its price, for the form; a
// generated video answers the seed asked beside the one made with, and what its billed tokens cost; the Studio's
// card has the tokens.
func TestTheFormReadsTheModelsCapabilitiesAndAVideoItsCost(t *testing.T) {
	t.Parallel()

	w, _, _, owner := studioWorld(t)
	w.withGenerated()

	providers, err := owner.GetVideoProvidersWithResponse(t.Context())
	require.NoError(t, err)
	require.NotNil(t, providers.JSON200, string(providers.Body))
	require.Len(t, providers.JSON200.Providers, 1)

	c := providers.JSON200.Providers[0].Capabilities
	assert.Equal(t, "Seedance 2.5", c.Name)
	assert.True(t, c.Known)
	assert.Equal(t, 4, c.MinDuration)
	assert.True(t, c.Audio)
	assert.Contains(t, c.Prices, openapi.VideoPrice{Resolution: "720p", UsdPerMillionTokens: 10})
	assert.Equal(t, []openapi.VideoReferenceTask{"reference", "edit", "extend"}, c.Tasks)

	w.exec(`INSERT INTO video_generations (id, state, provider, model, prompt, params, task_id, key_name, requested_by,
		expires_at, seed, completion_tokens, duration_s, resolution, created_at, updated_at)
		VALUES ('vgen_dddddddddddddddddddddddddd', 'succeeded', 'seedance', 'doubao-seedance-2-5-260628', 'A cat',
		'{"seed":42,"mode":"references","task":"edit"}', 'cgt-1', 'video-seedance', 'owner', 0, 78674, 108000, 5,
		'720p', 1, 1)`)

	got, err := owner.GetVideoGenerationWithResponse(t.Context(), "vgen_dddddddddddddddddddddddddd")
	require.NoError(t, err)
	require.NotNil(t, got.JSON200, string(got.Body))
	assert.Equal(t, ptr(int64(42)), got.JSON200.RequestedSeed)
	assert.Equal(t, ptr(openapi.VideoReferenceTask("edit")), got.JSON200.Task)
	assert.Equal(t, ptr(int64(78674)), got.JSON200.Seed)
	require.NotNil(t, got.JSON200.CostUsd)
	assert.InDelta(t, 1.08, *got.JSON200.CostUsd, 1e-9)

	items := studioList(t, owner, openapi.ListStudioItemsParams{})
	require.Len(t, items.Data, 1)
	assert.Equal(t, ptr(int64(108000)), items.Data[0].Tokens)
}
