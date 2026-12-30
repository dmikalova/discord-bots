package assessments

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

func TestOnlyNotFoundAndGoneAreFinalImages(t *testing.T) {
	for code, final := range map[int]bool{
		http.StatusNotFound: true, http.StatusGone: true,
		http.StatusTooManyRequests: false, http.StatusRequestTimeout: false,
		http.StatusForbidden: false, http.StatusInternalServerError: false,
	} {
		var status atomic.Int32

		status.Store(int32(code))

		images := imageServer(t, &status)

		e := newEnv(t)
		it := item("r1")
		it.Images = []string{images.URL + "/a.webp"}
		e.codex.items = []Item{it}
		e.once(t)

		// A transient failure marks the body part as partial.
		got := strings.HasSuffix(digestOf(e.st.posts["g1"]["r1"])[partBody], partialMark)
		if got == final {
			t.Errorf("status %d: partial = %v, want %v", code, got, !final)
		}
	}
}

func TestClosedNewPostWithAWaitingRenameIsNeverReopened(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	// The ruling ends, but the rename of the thread has to wait.
	e.p.renames = map[string][]time.Time{"t1": {e.now, e.now}}
	e.codex.items = nil
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.once(t)

	post := e.st.posts["g1"]["r1"]
	if post.Open || post.Format >= FormatVersion || !strings.HasPrefix(post.NoteID, closedMark) {
		t.Fatalf("post %+v", post)
	}

	// A new proposal: a new thread, and the thread of the published ruling stays.
	e.codex.items = items("r1")
	e.dc.reset()
	e.once(t)

	if len(e.dc.started) != 1 || e.st.posts["g1"]["r1"].ThreadID != "t2" ||
		!e.st.posts["g1"]["r1"].Open {
		t.Errorf("started %v post %+v edits %v", e.dc.started, e.st.posts["g1"]["r1"], e.dc.edits)
	}

	for _, ed := range e.dc.edits {
		if strings.HasPrefix(ed, "t1 ") {
			t.Errorf("the closed thread was edited: %v", e.dc.edits)
		}
	}
}

func TestForumWide403GivesUpNothing(t *testing.T) {
	e := newEnv(t)

	var logs strings.Builder

	e.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	e.codex.items = items("r1", "r2")
	e.once(t)

	// The bot loses a permission in the whole forum for a while.
	e.codex.items = nil
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.codex.ended["r2"] = ended(item("r2"), "published")
	e.dc.editErr["t1"] = errForbidden(50013)
	e.dc.editErr["t2"] = errForbidden(50013)

	if err := e.p.Once(t.Context()); err == nil {
		t.Fatal("no error")
	}

	for _, id := range []string{"r1", "r2"} {
		if !e.st.posts["g1"][id].Open {
			t.Errorf("%s was given up: %+v", id, e.st.posts["g1"][id])
		}
	}

	// A retry at most once an hour.
	e.dc.reset()
	e.now = e.now.Add(30 * time.Minute)
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("calls within the hour: %d", e.dc.calls)
	}

	// The permission is back.
	delete(e.dc.editErr, "t1")
	delete(e.dc.editErr, "t2")

	e.now = e.now.Add(31 * time.Minute)
	e.once(t)

	if e.st.posts["g1"]["r1"].Open || e.st.posts["g1"]["r2"].Open {
		t.Errorf("posts %+v %+v", e.st.posts["g1"]["r1"], e.st.posts["g1"]["r2"])
	}
}

func TestArchivedCodeWithStatus400GivesUpAClose(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	e.dc.locked = map[string]bool{"t1": true}
	e.dc.editErr["t1"] = &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusBadRequest},
		Message:  &discordgo.APIErrorMessage{Code: 50083},
	}
	e.codex.items = nil
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.once(t)

	if post := e.st.posts["g1"]["r1"]; post.Open || post.Format != FormatFinal ||
		strings.HasPrefix(post.NoteID, lockedMark) {
		t.Errorf("post %+v", post)
	}
}

func TestReopenThatFailsPartWayKeepsItsPlace(t *testing.T) {
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		"r1": {RulingID: "r1", ThreadID: "t1", Digest: "a:b:c"},
	}
	e.dc.n = 1
	e.codex.items = items("r1")
	e.dc.bodyErr = map[string]error{"t1": fmt.Errorf("boom")}

	if err := e.p.Once(t.Context()); err == nil {
		t.Fatal("no error")
	}

	// The thread is open, so the post is open, and not archived again.
	post := e.st.posts["g1"]["r1"]
	if !post.Open || post.Format >= FormatVersion || len(e.dc.started) != 0 ||
		slices.Contains(e.dc.edits, "t1 archived=true") {
		t.Fatalf("post %+v edits %v started %v", post, e.dc.edits, e.dc.started)
	}

	// The normal path of an open post finishes the rest.
	e.dc.bodyErr = nil
	e.dc.reset()
	e.once(t)

	if post := e.st.posts["g1"]["r1"]; !post.Open || post.Format != FormatVersion ||
		len(e.dc.bodies) != 1 {
		t.Errorf("post %+v bodies %v", post, e.dc.bodies)
	}
}

func TestLockedWaitingPostIsRetriedOnceAnHour(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	// A moderator locks and archives the post. Discord refuses the unarchive
	// with the code 50083 and the status 400.
	e.dc.archived = map[string]bool{"t1": true}
	e.dc.editErr["t1"] = &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusBadRequest},
		Message:  &discordgo.APIErrorMessage{Code: 50083},
	}

	var logs strings.Builder

	e.p.Log = slog.New(slog.NewTextHandler(&logs, nil))

	_ = e.p.Once(t.Context())

	if strings.Count(logs.String(), "try again in an hour") != 1 ||
		!e.st.posts["g1"]["r1"].Open {
		t.Fatalf("log %q post %+v", logs.String(), e.st.posts["g1"]["r1"])
	}

	// No call and no warning for the next 59 minutes.
	e.dc.reset()
	e.now = e.now.Add(59 * time.Minute)
	e.once(t)

	if e.dc.calls != 0 || strings.Count(logs.String(), "try again in an hour") != 1 {
		t.Errorf("calls %d log %q", e.dc.calls, logs.String())
	}

	// Then one try again.
	e.now = e.now.Add(2 * time.Minute)
	_ = e.p.Once(t.Context())

	if strings.Count(logs.String(), "try again in an hour") != 2 {
		t.Errorf("log %q", logs.String())
	}
}

func TestReactionsAndMembersWaitForTheirLimit(t *testing.T) {
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		"r1": {
			RulingID: "r1",
			ThreadID: "t1",
			Open:     true,
			Pinned:   true,
			Revision: 1,
			Digest:   "a:b",
		},
	}
	e.dc.n = 1
	e.dc.strict = true
	e.codex.items = items("r1")

	e.once(t)

	// The second reaction and the second member add get a 429 unless they wait.
	if len(e.dc.reacts) != 3 || len(e.dc.joins) != 2 ||
		e.st.posts["g1"]["r1"].Format != FormatVersion {
		t.Errorf("reacts %v joins %v post %+v", e.dc.reacts, e.dc.joins, e.st.posts["g1"]["r1"])
	}
}

func TestReactionsComeLastAndAreBestEffort(t *testing.T) {
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		"r1": {
			RulingID: "r1",
			ThreadID: "t1",
			Open:     true,
			Pinned:   true,
			Revision: 1,
			Digest:   "a:b",
		},
	}
	e.dc.n = 1
	e.dc.reactErr = errLimit(time.Hour)
	e.codex.items = items("r1")

	e.once(t)

	// The body is written and the post is in the new layout, though no reaction
	// could go.
	if len(e.dc.bodies) != 1 || e.st.posts["g1"]["r1"].Format != FormatVersion {
		t.Errorf("bodies %v post %+v", e.dc.bodies, e.st.posts["g1"]["r1"])
	}
}

func TestFailedFollowerAddIsRetried(t *testing.T) {
	e := newEnv(t)

	var logs strings.Builder

	e.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	e.dc.addErr = &discordgo.RESTError{Response: &http.Response{StatusCode: 503}}
	e.codex.items = items("r1")

	e.once(t)
	e.once(t)

	if digestOf(e.st.posts["g1"]["r1"])[partFollowers] != "" ||
		strings.Count(logs.String(), "add a follower") != 1 {
		t.Fatalf("post %+v log %q", e.st.posts["g1"]["r1"], logs.String())
	}

	// A user that cannot join (a 404) is no failure.
	e.dc.addErr = &discordgo.RESTError{Response: &http.Response{StatusCode: 404}}
	e.once(t)

	if digestOf(e.st.posts["g1"]["r1"])[partFollowers] == "" {
		t.Errorf("post %+v", e.st.posts["g1"]["r1"])
	}
}

func TestNoActiveListNoEdits(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	e.dc.activeErr = fmt.Errorf("boom")
	e.codex.items = items("r2")
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 || len(e.dc.started) != 0 || !e.st.posts["g1"]["r1"].Open {
		t.Errorf("calls %d started %v", e.dc.calls, e.dc.started)
	}
}

func TestArchivedCodeAloneIsNotLocked(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	e.dc.editErr["t1"] = &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusBadRequest},
		Message:  &discordgo.APIErrorMessage{Code: 50083},
	}
	e.codex.items = nil
	e.codex.ended["r1"] = ended(item("r1"), "published")

	_ = e.p.Once(t.Context())

	if !e.st.posts["g1"]["r1"].Open {
		t.Errorf("an unlocked thread was given up: %+v", e.st.posts["g1"]["r1"])
	}
}

func errUnknownMessage() error {
	return &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusNotFound},
		Message:  &discordgo.APIErrorMessage{Code: discordgo.ErrCodeUnknownMessage},
	}
}

func TestDeletedMessages(t *testing.T) {
	e := newEnv(t)
	it := item("r1")
	it.Change = "edit"
	it.AnswerDiff = []DiffPart{{"=", "Text "}, {"-", "r1"}, {"+", "r1b"}}
	e.codex.items = []Item{it}
	e.once(t)

	// The diff message is deleted: the next edit of it sends a new one.
	old := e.st.posts["g1"]["r1"].DiffID
	e.dc.msgErr = map[string]error{"t1/" + old: errUnknownMessage()}
	it.AnswerDiff = []DiffPart{{"=", "Text "}, {"-", "r1"}, {"+", "r1c"}}
	e.codex.items = []Item{it}
	e.dc.reset()
	e.once(t)

	if id := e.st.posts["g1"]["r1"].DiffID; id == "" || id == old || len(e.dc.sent) != 1 {
		t.Errorf("diff id %q, was %q, sent %v", id, old, e.dc.sent)
	}

	// The first message is deleted: the body counts as written, with no error.
	e.dc.msgErr = map[string]error{"t1/t1": errUnknownMessage()}
	it.Answer = "A new text."
	e.codex.items = []Item{it}
	e.dc.reset()
	e.once(t)

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls for a deleted first message: %d", e.dc.calls)
	}
}

func TestLockedPostIsTriedAgainOnceADay(t *testing.T) {
	e := newEnv(t)
	oldClosed(t, e, 1)

	// The old bot locked the thread, and the bot cannot open it.
	e.dc.editErr["t1"] = errForbidden(codeMissingAccess)
	e.dc.locked = map[string]bool{"t1": true}
	e.once(t)

	post := e.st.posts["g1"]["r1"]
	if post.Open || post.Format >= FormatVersion || !strings.HasPrefix(post.NoteID, lockedMark) {
		t.Fatalf("post %+v", post)
	}

	first := post.NoteID

	// Within the day the poster does not ask for it and does not call Discord.
	e.now = e.now.Add(23 * time.Hour)
	e.dc.reset()
	e.once(t)

	if len(e.codex.last.Legacy) != 0 || e.dc.calls != 0 {
		t.Fatalf("legacy %v calls %d", e.codex.last.Legacy, e.dc.calls)
	}

	// After the day: asked once, and still locked: the marker is set again.
	e.now = e.now.Add(2 * time.Hour)
	e.once(t)

	if !slices.Equal(e.codex.last.Legacy, []string{"r1"}) ||
		e.st.posts["g1"]["r1"].NoteID == first ||
		!strings.HasPrefix(e.st.posts["g1"]["r1"].NoteID, lockedMark) {
		t.Fatalf("legacy %v post %+v", e.codex.last.Legacy, e.st.posts["g1"]["r1"])
	}

	// The permission came: the next try rewrites the post, and the marker goes.
	delete(e.dc.editErr, "t1")

	e.now = e.now.Add(25 * time.Hour)
	e.dc.reset()
	e.once(t)

	post = e.st.posts["g1"]["r1"]
	if post.Format != FormatVersion || post.NoteID != "" || post.Open ||
		!slices.Equal(e.dc.edits, []string{
			"t1 name=✅ Published: Card r1 archived=false locked=false tags=[tag-New tag-Published]",
			"t1 archived=true",
		}) {
		t.Errorf("post %+v edits %v", post, e.dc.edits)
	}

	e.once(t)

	if len(e.codex.last.Legacy) != 0 {
		t.Errorf("legacy after the rewrite: %v", e.codex.last.Legacy)
	}
}

func TestEarlierGivenUpPostsAreTriedOnce(t *testing.T) {
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		// Given up by the first version: closed, FormatVersion, never written.
		"p1": {RulingID: "p1", ThreadID: "t1", Format: FormatVersion, Digest: "::::"},
		"p2": {RulingID: "p2", ThreadID: "t2", Format: FormatVersion, Digest: "::::"},
		"p3": {RulingID: "p3", ThreadID: "t3", Format: FormatVersion, Digest: "::::"},
		// Not old: rewritten, closed by the bot, and final.
		"ok": {RulingID: "ok", ThreadID: "t4", Format: FormatVersion, Digest: "t:b:c:d:f"},
		"closed": {
			RulingID: "closed",
			ThreadID: "t5",
			Format:   FormatVersion,
			NoteID:   closedMark + "m1",
		},
		"final": {RulingID: "final", ThreadID: "t6", Format: FormatFinal},
	}

	for _, id := range []string{"p1", "p2", "p3"} {
		e.codex.ended[id] = ended(item(id), "published")
	}

	e.dc.n = 6

	e.once(t) // the first run learns the server

	// p2 is locked, p3 is deleted, p1 is fine.
	e.dc.editErr["t2"] = errForbidden(codeMissingAccess)
	e.dc.editErr["t3"] = errNotFound()
	e.dc.locked = map[string]bool{"t2": true}
	e.dc.reset()
	e.once(t)

	if !slices.Equal(e.codex.last.Legacy, []string{"p1", "p2", "p3"}) {
		t.Fatalf("legacy %v", e.codex.last.Legacy)
	}

	posts := e.st.posts["g1"]
	if posts["p1"].Format != FormatVersion || digestOf(posts["p1"])[partTitle] == "" ||
		posts["p2"].Format >= FormatVersion || !strings.HasPrefix(posts["p2"].NoteID, lockedMark) ||
		posts["p3"].Format != FormatFinal {
		t.Fatalf("p1 %+v\np2 %+v\np3 %+v", posts["p1"], posts["p2"], posts["p3"])
	}

	// Nothing is asked again today.
	e.dc.reset()
	e.once(t)

	if len(e.codex.last.Legacy) != 0 || e.dc.calls != 0 {
		t.Errorf("legacy %v calls %d", e.codex.last.Legacy, e.dc.calls)
	}
}

func TestLockedNewLayoutPostIsLeftAlone(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	// The bot closed this post once and wrote its close note. A moderator locked
	// the thread since.
	post := e.st.posts["g1"]["r1"]
	post.NoteID = closedMark + "m9"
	e.st.posts["g1"]["r1"] = post
	e.p.posts = nil

	e.dc.editErr["t1"] = errForbidden(codeMissingAccess)
	e.dc.locked = map[string]bool{"t1": true}
	e.codex.items = nil
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.once(t)

	// It is final, and it keeps its NoteID: no daily try, no rewrite.
	got := e.st.posts["g1"]["r1"]
	if got.Open || got.Format != FormatFinal || got.NoteID != closedMark+"m9" {
		t.Fatalf("post %+v", got)
	}

	delete(e.dc.editErr, "t1")

	e.now = e.now.Add(48 * time.Hour)
	e.dc.reset()
	e.once(t)
	e.once(t)

	if len(e.codex.last.Legacy) != 0 || e.dc.calls != 0 {
		t.Errorf("legacy %v calls %d", e.codex.last.Legacy, e.dc.calls)
	}
}

func TestEarlierGivenUpRowNeverHoldsItsRuling(t *testing.T) {
	// The thread is paused: the row cannot open this run, and the ruling gets a
	// new thread at once.
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		"z9": {RulingID: "z9", ThreadID: "t9", Format: FormatVersion, Digest: "::::"},
	}
	e.dc.n = 9
	e.p.pause = map[string]time.Time{"t9": e.now.Add(time.Hour)}
	e.codex.items = items("z9")

	e.once(t)

	if post := e.st.posts["g1"]["z9"]; !post.Open || post.ThreadID != "t10" {
		t.Errorf("paused: post %+v started %v", post, e.dc.started)
	}

	// The batch is full: three posts that the old bot closed come first.
	e = newEnv(t)
	oldClosed(t, e, 3)
	e.st.posts["g1"]["z9"] = store.Post{
		RulingID: "z9", ThreadID: "t9", Format: FormatVersion, Digest: "::::",
	}
	e.p.posts = nil
	e.dc.n = 9
	e.codex.items = items("z9")
	e.once(t)

	if post := e.st.posts["g1"]["z9"]; !post.Open || post.ThreadID != "t10" {
		t.Errorf("batch full: post %+v started %v", post, e.dc.started)
	}

	for _, id := range []string{"r1", "r2", "r3"} {
		if e.st.posts["g1"][id].Format != FormatVersion {
			t.Errorf("%s %+v", id, e.st.posts["g1"][id])
		}
	}

	// A row of the old layout (Format below FormatVersion) still opens in place.
	e = newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{
		"z9": {RulingID: "z9", ThreadID: "t9", Digest: "a:b:c"},
	}
	e.dc.n = 9
	e.codex.items = items("z9")
	e.once(t)

	if post := e.st.posts["g1"]["z9"]; !post.Open || post.ThreadID != "t9" ||
		len(e.dc.started) != 0 {
		t.Errorf("old row: post %+v started %v", post, e.dc.started)
	}
}
