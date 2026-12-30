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

	e.dc.editErr["t1"] = &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusBadRequest},
		Message:  &discordgo.APIErrorMessage{Code: 50083},
	}
	e.codex.items = nil
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.once(t)

	if post := e.st.posts["g1"]["r1"]; post.Open || post.Format != FormatVersion {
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
