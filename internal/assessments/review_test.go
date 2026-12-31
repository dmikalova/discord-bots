package assessments

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

// errNotFound is what Discord answers for a thread that was deleted.
func errNotFound() error {
	return &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusNotFound},
		Message:  &discordgo.APIErrorMessage{Code: discordgo.ErrCodeUnknownChannel},
	}
}

func errLimit(wait time.Duration) error {
	return &discordgo.RateLimitError{RateLimit: &discordgo.RateLimit{
		TooManyRequests: &discordgo.TooManyRequests{RetryAfter: wait}, URL: "https://x/limit",
	}}
}

// oldClosed puts closed posts of the old layout in the store: the rulings
// r1..rn in the threads t1..tn, each with an ended ruling in Codex.
func oldClosed(t *testing.T, e *env, n int, images ...string) {
	e.st.posts["g1"] = map[string]store.Post{}

	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("r%d", i)
		e.st.posts["g1"][id] = store.Post{
			RulingID: id,
			ThreadID: fmt.Sprintf("t%d", i),
			Digest:   "a:b:c",
		}
		end := ended(item(id), "published")
		end.Images = images
		e.codex.ended[id] = end
	}

	e.dc.n = n
	e.once(t) // the first run learns that the server has a forum
}

func TestOldClosedPostThatWaitsAgainOpensInPlace(t *testing.T) {
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		"r1": {RulingID: "r1", ThreadID: "t1", Digest: "a:b:c"},
	}
	e.dc.n = 1
	e.codex.items = items("r1")

	e.once(t)

	// One edit opens, unlocks, renames and tags the thread, and it stays open.
	// No new thread starts.
	if !slices.Equal(e.dc.edits, []string{
		"t1 name=✏️ New: Card r1 archived=false locked=false tags=[tag-New]",
	}) || len(e.dc.bodies) != 1 || len(e.dc.reacts) != 3 || len(e.dc.started) != 0 {
		t.Fatalf("edits %v bodies %v reacts %v started %v",
			e.dc.edits, e.dc.bodies, e.dc.reacts, e.dc.started)
	}

	post := e.st.posts["g1"]["r1"]
	if post.ThreadID != "t1" || !post.Open || post.Format != FormatVersion ||
		!slices.Equal(e.dc.joins, []string{"t1 u-judge", "t1 u-editor"}) {
		t.Errorf("post %+v joins %v", post, e.dc.joins)
	}

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls for the reopened post: %d", e.dc.calls)
	}
}

func TestOldClosedPostWaitsForItsRenameAndAPlace(t *testing.T) {
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		"r1": {RulingID: "r1", ThreadID: "t1", Digest: "a:b:c"},
	}
	e.dc.n = 1
	e.codex.items = items("r1")
	e.p.renames = map[string][]time.Time{"t1": {e.now, e.now}}

	e.once(t)

	// No call, no new thread: the post opens when its rename can go out.
	if e.dc.calls != 0 || e.st.posts["g1"]["r1"].Open {
		t.Fatalf("edits %v started %v", e.dc.edits, e.dc.started)
	}

	e.now = e.now.Add(renameWindow)
	e.once(t)

	if !e.st.posts["g1"]["r1"].Open || len(e.dc.started) != 0 {
		t.Errorf("started %v post %+v", e.dc.started, e.st.posts["g1"]["r1"])
	}

	// With MaxOpen posts open there is no place: it opens when one closes.
	e = newEnv(t)
	e.codex.items = items("r0", "r1", "r2", "r3", "r4")
	e.once(t)

	e.st.posts["g1"]["old"] = store.Post{RulingID: "old", ThreadID: "t90", Digest: "a:b:c"}
	e.codex.items = append(e.codex.items, item("old"))
	e.p.posts = nil
	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 || e.st.posts["g1"]["old"].Open {
		t.Errorf("no place: edits %v started %v", e.dc.edits, e.dc.started)
	}
}

func errForbidden(code int) error {
	return &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusForbidden},
		Message:  &discordgo.APIErrorMessage{Code: code},
	}
}

func TestLockedOldPostIsGivenUp(t *testing.T) {
	e := newEnv(t)

	var logs strings.Builder

	e.p.Log = slog.New(slog.NewTextHandler(&logs, nil))

	// The old closed post of r1 is locked, and its ruling waits again: the
	// ruling gets a new thread, which replaces the row.
	e.st.posts["g1"] = map[string]store.Post{
		"r1": {RulingID: "r1", ThreadID: "t1", Digest: "a:b:c"},
		"r2": {RulingID: "r2", ThreadID: "t2", Digest: "a:b:c"},
	}
	e.dc.n = 2
	e.dc.editErr["t1"] = errForbidden(50083)
	e.dc.locked = map[string]bool{"t1": true}
	e.dc.editErr["t2"] = errForbidden(50013)
	e.dc.locked["t2"] = true
	e.codex.ended["r2"] = ended(item("r2"), "published")
	e.codex.items = items("r1")

	e.once(t) // the first run learns the server

	e.once(t)

	post := e.st.posts["g1"]["r1"]
	if !post.Open || post.ThreadID != "t3" || len(e.dc.started) != 1 {
		t.Errorf("r1 %+v started %v", post, e.dc.started)
	}

	if p := e.st.posts["g1"]["r2"]; p.Open || p.Format >= FormatVersion ||
		!strings.HasPrefix(p.NoteID, lockedMark) {
		t.Errorf("r2 %+v", p)
	}

	if strings.Count(logs.String(), "give up on a post") != 2 {
		t.Errorf("log %q", logs.String())
	}

	// No more tries.
	delete(e.dc.editErr, "t1")
	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 || strings.Count(logs.String(), "give up on a post") != 2 {
		t.Errorf("calls %d", e.dc.calls)
	}
}

func TestCloseOfALockedPostGoesOn(t *testing.T) {
	e := newEnv(t)

	var list []Item
	for i := range 6 {
		list = append(list, item(fmt.Sprintf("r%d", i)))
	}

	e.codex.items = list
	e.once(t)

	// The post t1 is locked, and its ruling ended.
	e.dc.locked = map[string]bool{"t1": true}
	e.dc.editErr["t1"] = errForbidden(50013)
	e.codex.items = list[1:]
	e.codex.ended["r0"] = ended(list[0], "published")
	e.dc.reset()
	e.once(t)

	// The post is closed in the store, and its place goes to the next ruling.
	if e.st.posts["g1"]["r0"].Open || len(e.dc.started) != 1 {
		t.Errorf("post %+v started %v", e.st.posts["g1"]["r0"], e.dc.started)
	}
}

func TestPlain404IsNoDeletedThread(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	// A 404 without the code of an unknown channel is an error, not a delete.
	e.dc.editErr["t1"] = &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusNotFound},
	}

	it := item("r1")
	it.Approvals = 1
	e.codex.items = []Item{it}

	if err := e.p.Once(t.Context()); err == nil || !e.st.posts["g1"]["r1"].Open {
		t.Errorf("err %v post %+v", err, e.st.posts["g1"]["r1"])
	}
}

func TestDeletedThreadFreesItsPlace(t *testing.T) {
	e := newEnv(t)

	var list []Item
	for i := range 6 {
		list = append(list, item(fmt.Sprintf("r%d", i)))
	}

	e.codex.items = list
	e.once(t)

	if len(e.dc.started) != MaxOpen {
		t.Fatalf("started %v", e.dc.started)
	}

	// Someone deletes the thread t1. The next change of its post fails.
	e.dc.editErr["t1"] = errNotFound()
	list[0].Approvals = 1
	e.dc.reset()
	e.once(t)

	// The post is given up, and its ruling gets a new thread in its place.
	post := e.st.posts["g1"]["r0"]
	if !post.Open || post.ThreadID == "t1" || len(e.dc.started) != 1 {
		t.Errorf("post %+v started %v", post, e.dc.started)
	}

	// A deleted closed post of the old layout is done, and costs no batch slot.
	e = newEnv(t)
	oldClosed(t, e, 4)
	e.dc.editErr["t1"] = errNotFound()
	e.dc.reset()
	e.once(t)

	if e.st.posts["g1"]["r1"].Format != FormatFinal {
		t.Errorf("r1 %+v", e.st.posts["g1"]["r1"])
	}

	for _, id := range []string{"r2", "r3", "r4"} {
		if e.st.posts["g1"][id].Format != FormatVersion {
			t.Errorf("%s was not rewritten in the same run: %+v", id, e.st.posts["g1"][id])
		}
	}
}

func TestBlockedRenameCostsNoBatchSlot(t *testing.T) {
	e := newEnv(t)
	oldClosed(t, e, 4)
	e.p.renames = map[string][]time.Time{"t1": {e.now, e.now}}
	e.dc.reset()
	e.once(t)

	// t1 waits for its rename and is not touched. t2, t3 and t4 are done.
	for _, ed := range e.dc.edits {
		if strings.HasPrefix(ed, "t1 ") {
			t.Errorf("a blocked post was touched: %v", e.dc.edits)
		}
	}

	if e.st.posts["g1"]["r1"].Format != 0 {
		t.Errorf("r1 %+v", e.st.posts["g1"]["r1"])
	}

	for _, id := range []string{"r2", "r3", "r4"} {
		if e.st.posts["g1"][id].Format != FormatVersion {
			t.Errorf("%s %+v", id, e.st.posts["g1"][id])
		}
	}

	// Later it goes out.
	e.now = e.now.Add(renameWindow)
	e.dc.reset()
	e.once(t)

	if e.st.posts["g1"]["r1"].Format != FormatVersion {
		t.Errorf("r1 after the window %+v", e.st.posts["g1"]["r1"])
	}
}

// imageServer answers each image with the status in code, or with an image
// for 200.
func imageServer(t *testing.T, code *atomic.Int32) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if c := int(code.Load()); c != http.StatusOK {
			http.Error(w, "no", c)

			return
		}

		w.Header().Set("Content-Type", "image/webp")
		_, _ = io.WriteString(w, "webp")
	}))
	t.Cleanup(srv.Close)

	return srv
}

func TestImageGoneIsFinal(t *testing.T) {
	var code atomic.Int32

	code.Store(http.StatusNotFound)

	images := imageServer(t, &code)

	e := newEnv(t)
	it := item("r1")
	it.Images = []string{images.URL + "/a.webp", images.URL + "/b.webp"}
	e.codex.items = []Item{it}

	// The thread starts with the images that loaded, and the body is done.
	e.once(t)

	if len(e.dc.starts[0].Files) != 0 {
		t.Fatalf("files %v", e.dc.starts[0].Files)
	}

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls for a gone image: %d", e.dc.calls)
	}
}

func TestImageServerDownBacksOff(t *testing.T) {
	var code atomic.Int32

	code.Store(http.StatusInternalServerError)

	images := imageServer(t, &code)

	e := newEnv(t)
	it := item("r1")
	it.Images = []string{images.URL + "/a.webp", images.URL + "/b.webp"}
	e.codex.items = []Item{it}

	// The thread starts without its images.
	e.once(t)

	if len(e.dc.starts[0].Files) != 0 {
		t.Fatalf("files %v", e.dc.starts[0].Files)
	}

	// Within the hour no edit and no download.
	e.dc.reset()
	e.now = e.now.Add(30 * time.Minute)
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("calls within the hour: %d", e.dc.calls)
	}

	// After the hour the images still fail: no edit, and the wait starts again.
	e.now = e.now.Add(31 * time.Minute)
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("an edit that changes nothing: %d calls", e.dc.calls)
	}

	e.now = e.now.Add(10 * time.Minute)
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("calls while the wait runs: %d", e.dc.calls)
	}

	// A V2 edit would drop the images that the message has: a new text waits
	// for the image retry, and goes out after one hour at the latest.
	it.Answer = "A new text."
	e.codex.items = []Item{it}
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("a V2 edit that drops the images: %d calls", e.dc.calls)
	}

	e.now = e.now.Add(30 * time.Minute)
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("calls while the edit waits: %d", e.dc.calls)
	}

	e.now = e.now.Add(31 * time.Minute)
	e.once(t)

	// A V2 message names its images in the gallery: the edit carries the files
	// that loaded, none now.
	if len(e.dc.edited) != 1 || len(e.dc.edited[0].Files) != 0 ||
		e.dc.edited[0].Attachments == nil ||
		len(innerComponents(*e.dc.edited[0].Components)) != 2 {
		t.Fatalf("edited %+v", e.dc.edited)
	}

	// The images load after the next wait: the edit replaces the attachments.
	code.Store(http.StatusOK)

	e.dc.reset()
	e.now = e.now.Add(imageRetry)
	e.once(t)

	if len(e.dc.edited) != 1 || len(e.dc.edited[0].Files) != 2 ||
		e.dc.edited[0].Attachments == nil {
		t.Fatalf("edited %+v", e.dc.edited)
	}

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls %d", e.dc.calls)
	}
}

func TestBrokenImagesStayInTheBatch(t *testing.T) {
	var code atomic.Int32

	code.Store(http.StatusInternalServerError)

	images := imageServer(t, &code)

	e := newEnv(t)
	oldClosed(t, e, 4, images.URL+"/a.webp")

	// The first batch renames 3 posts. The images do not keep a post in the batch:
	// the next run takes the fourth.
	e.dc.reset()
	e.once(t)

	if len(e.dc.edits) != 6 {
		t.Fatalf("first batch: edits %v", e.dc.edits)
	}

	e.dc.reset()
	e.once(t)

	if len(e.dc.edits) != 2 || !strings.HasPrefix(e.dc.edits[0], "t4 name=") {
		t.Fatalf("second batch: edits %v", e.dc.edits)
	}

	// The conversion to V2 would drop the images that the posts have: no body
	// goes out while the images fail, and nothing opens the threads for it.
	if len(e.dc.bodies) != 0 {
		t.Fatalf("bodies while the images fail: %v", e.dc.bodies)
	}

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("calls while the bodies wait: %d", e.dc.calls)
	}

	// An hour later the images still fail: the bodies go out in a batch of 3,
	// without images, and the fourth follows.
	e.now = e.now.Add(imageRetry)
	e.once(t)

	if len(e.dc.bodies) != MigrateBatch {
		t.Fatalf("first batch: bodies %v", e.dc.bodies)
	}

	e.dc.reset()
	e.once(t)

	if len(e.dc.bodies) != 1 {
		t.Fatalf("second batch: bodies %v", e.dc.bodies)
	}

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls after the migration: %d", e.dc.calls)
	}
}

// A closed post gets no message: Discord shows the rename. A retry of the
// archive sends nothing either, and the close mark tells the post from one that
// the old bot closed.
func TestCloseSendsNoNote(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	e.codex.items = nil
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.dc.archiveErr = map[string]error{"t1": fmt.Errorf("boom")}
	e.dc.reset()

	for range 2 {
		if err := e.p.Once(t.Context()); err == nil {
			t.Fatal("the archive failed and the run did not")
		}
	}

	if !e.st.posts["g1"]["r1"].Open {
		t.Fatalf("a failed archive closed the post: %+v", e.st.posts["g1"]["r1"])
	}

	e.dc.archiveErr = nil
	e.once(t)

	post := e.st.posts["g1"]["r1"]
	if len(e.dc.sent) != 0 || len(e.dc.sentFull) != 0 || post.Open || post.NoteID != closedMark {
		t.Errorf("sent %v post %+v", e.dc.sent, post)
	}

	// The post that the new bot closed does not open in place, also when its
	// rename waited and the post still counts as old; a post of the old bot does.
	late := post
	late.Format = FormatVersion - 1

	if reopenable(late) {
		t.Errorf("a post closed by the bot is reopenable: %+v", late)
	}

	old := store.Post{RulingID: "r9", ThreadID: "t9"}
	if !reopenable(old) {
		t.Errorf("a post of the old bot is not reopenable: %+v", old)
	}

	// An older bot kept the ID of its close note after the mark: it still counts.
	late.NoteID = closedMark + "m1"

	if reopenable(late) {
		t.Errorf("a post with an old close mark is reopenable: %+v", late)
	}
}

func TestFailedFollowUpStillCountsTheNewPost(t *testing.T) {
	e := newEnv(t)

	var list []Item
	for i := range 7 {
		list = append(list, item(fmt.Sprintf("r%d", i)))
	}

	// The diff message of the first post fails after its thread started.
	list[0].AnswerDiff = []DiffPart{{"=", "Text "}, {"-", "a"}, {"+", "b"}}
	e.dc.sendErr = map[string]error{"t1": fmt.Errorf("boom")}
	e.codex.items = list

	if err := e.p.Once(t.Context()); err == nil {
		t.Fatal("the failure was lost")
	}

	if len(e.dc.started) != MaxOpen {
		t.Errorf("started %d posts, want %d: %v", len(e.dc.started), MaxOpen, e.dc.started)
	}
}

func TestEmojiVotesAreRemoved(t *testing.T) {
	e := newEnv(t)
	oldClosed(t, e, 3)

	var logs strings.Builder

	e.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	e.dc.reactErr = fmt.Errorf("missing permissions")
	e.dc.reset()
	e.once(t)

	// The whole emoji goes, not only the bot's own reaction.
	if len(e.dc.reacts) != 9 || e.dc.reacts[0] != "t1 ✅" {
		t.Errorf("reacts %v", e.dc.reacts)
	}

	if strings.Count(logs.String(), "emoji votes") != 1 {
		t.Errorf("log %q", logs.String())
	}
}

func TestRateLimitedMessageStillArchivesAgain(t *testing.T) {
	e := newEnv(t)
	oldClosed(t, e, 1)
	e.dc.bodyErr = map[string]error{"t1": errLimit(time.Hour)}
	e.dc.reset()
	e.once(t)

	// The message edit was limited, and the thread went back to archived.
	if !slices.Equal(e.dc.edits, []string{
		"t1 name=✅ Published: Card r1 archived=false locked=false tags=[tag-New tag-Published]",
		"t1 archived=true",
	}) {
		t.Fatalf("edits %v", e.dc.edits)
	}

	if e.st.posts["g1"]["r1"].Format != 0 {
		t.Errorf("post %+v", e.st.posts["g1"]["r1"])
	}
}

func TestArchivedPostClosesInOneEdit(t *testing.T) {
	// A moderator archived the post of r1, then the ruling ended.
	e := newEnv(t)
	e.codex.items = items("r1", "r2")
	e.once(t)

	e.dc.archived = map[string]bool{"t1": true}
	e.codex.items = items("r2")
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.dc.reset()
	e.once(t)

	if !slices.Equal(e.dc.edits, []string{
		"t1 name=✅ Published: Card r1 archived=false locked=false tags=[tag-New tag-Published]",
		"t1 archived=true",
	}) || len(e.dc.sent) != 0 ||
		e.st.posts["g1"]["r1"].Open {
		t.Fatalf("edits %v sent %v", e.dc.edits, e.dc.sent)
	}

	// Without an ended ruling the post opens and closes the same way.
	e.dc.archived = map[string]bool{"t2": true}
	e.codex.items = nil
	e.dc.reset()
	e.once(t)

	if !slices.Equal(e.dc.edits, []string{"t2 archived=false locked=false", "t2 archived=true"}) {
		t.Errorf("edits %v", e.dc.edits)
	}
}
