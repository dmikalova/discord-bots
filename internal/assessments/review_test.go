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
func oldClosed(t *testing.T, e *env, n int) {
	e.st.posts["g1"] = map[string]store.Post{}

	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("r%d", i)
		e.st.posts["g1"][id] = store.Post{
			RulingID: id,
			ThreadID: fmt.Sprintf("t%d", i),
			Digest:   "a:b:c",
		}
		e.codex.ended[id] = ended(item(id), "published")
	}

	e.dc.n = n
	e.once(t) // the first run learns that the server has a forum
}

func TestOldClosedPostThatWaitsAgainIsRewrittenFirst(t *testing.T) {
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		"r1": {RulingID: "r1", ThreadID: "t1", Digest: "a:b:c"},
	}
	e.dc.n = 1
	e.codex.items = items("r1")

	e.once(t)

	// The old thread: opened with the rename, edited, archived again, not
	// locked. Then the new thread.
	if !slices.Equal(e.dc.edits, []string{
		"t1 name=✏️ New: Card r1 archived=false locked=false tags=[tag-New]",
		"t1 archived=true",
	}) || len(e.dc.bodies) != 1 || len(e.dc.reacts) != 3 ||
		!slices.Equal(e.dc.started, []string{"forum1 ✏️ New: Card r1"}) {
		t.Fatalf("edits %v bodies %v reacts %v started %v",
			e.dc.edits, e.dc.bodies, e.dc.reacts, e.dc.started)
	}

	if post := e.st.posts["g1"]["r1"]; post.ThreadID != "t2" || !post.Open ||
		post.Format != FormatVersion {
		t.Errorf("post %+v", post)
	}
}

func TestOldClosedPostWaitsForItsRename(t *testing.T) {
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		"r1": {RulingID: "r1", ThreadID: "t1", Digest: "a:b:c"},
	}
	e.dc.n = 1
	e.codex.items = items("r1")
	e.p.renames = map[string][]time.Time{"t1": {e.now, e.now}}

	e.once(t)

	// No call, no new thread: the old thread would stay in the old layout.
	if e.dc.calls != 0 {
		t.Fatalf("edits %v started %v", e.dc.edits, e.dc.started)
	}

	e.now = e.now.Add(renameWindow)
	e.once(t)

	if len(e.dc.started) != 1 || e.st.posts["g1"]["r1"].ThreadID != "t2" {
		t.Errorf("started %v post %+v", e.dc.started, e.st.posts["g1"]["r1"])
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

	// The post closes, and its place goes to the next ruling.
	post := e.st.posts["g1"]["r0"]
	if post.Open || post.ThreadID != "t1" || len(e.dc.started) != 1 {
		t.Errorf("post %+v started %v", post, e.dc.started)
	}

	// A deleted closed post of the old layout is done, and costs no batch slot.
	e = newEnv(t)
	oldClosed(t, e, 4)
	e.dc.editErr["t1"] = errNotFound()
	e.dc.reset()
	e.once(t)

	if e.st.posts["g1"]["r1"].Format != FormatVersion {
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

func TestImageFailureKeepsTheImages(t *testing.T) {
	var broken atomic.Bool

	broken.Store(true)

	images := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if broken.Load() {
			http.Error(w, "no", http.StatusInternalServerError)

			return
		}

		w.Header().Set("Content-Type", "image/webp")
		_, _ = io.WriteString(w, "webp")
	}))
	t.Cleanup(images.Close)

	e := newEnv(t)
	it := item("r1")
	it.Images = []string{images.URL + "/a.webp", images.URL + "/b.webp"}
	e.codex.items = []Item{it}

	// The thread starts without its images, and the body waits.
	e.once(t)

	if len(e.dc.starts[0].Files) != 0 {
		t.Fatalf("files %v", e.dc.starts[0].Files)
	}

	// A run with images still broken edits the body, and keeps what the
	// message has: no files, no attachments.
	e.dc.reset()
	e.once(t)

	if len(e.dc.edited) != 1 || e.dc.edited[0].Files != nil || e.dc.edited[0].Attachments != nil {
		t.Fatalf("edited %+v", e.dc.edited)
	}

	// The images load: the edit replaces the attachments.
	broken.Store(false)
	e.dc.reset()
	e.once(t)

	if len(e.dc.edited) != 1 || len(e.dc.edited[0].Files) != 2 ||
		e.dc.edited[0].Attachments == nil {
		t.Fatalf("edited %+v", e.dc.edited)
	}

	// Nothing more to do.
	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls %d", e.dc.calls)
	}
}

func TestCloseNoteIsSentOnce(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	e.codex.items = nil
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.dc.archiveErr = map[string]error{"t1": fmt.Errorf("boom")}
	e.dc.reset()

	if err := e.p.Once(t.Context()); err == nil {
		t.Fatal("the archive failed and the run did not")
	}

	if err := e.p.Once(t.Context()); err == nil {
		t.Fatal("the archive failed and the run did not")
	}

	if len(e.dc.sent) != 1 {
		t.Fatalf("close notes %v", e.dc.sent)
	}

	e.dc.archiveErr = nil
	e.once(t)

	if len(e.dc.sent) != 1 || e.st.posts["g1"]["r1"].Open {
		t.Errorf("sent %v post %+v", e.dc.sent, e.st.posts["g1"]["r1"])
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

	if strings.Count(logs.String(), "Manage Messages") != 1 {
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
	}) || !slices.Equal(e.dc.sent, []string{"t1 This ruling has been published."}) ||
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
