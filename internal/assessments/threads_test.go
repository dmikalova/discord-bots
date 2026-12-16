package assessments

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/dmikalova/discord-bots/internal/store"
)

func TestFollowWakeImages(t *testing.T) {
	images := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing.webp" {
			http.NotFound(w, r)

			return
		}

		w.Header().Set("Content-Type", "image/webp")
		_, _ = io.WriteString(w, "webp")
	}))
	t.Cleanup(images.Close)

	list := items("r1")
	list[0].Images = []string{images.URL + "/anger.webp", images.URL + "/missing.webp"}

	var reported []string

	api := learnAPI(t, &list, []string{"g1"}, &reported)
	st := &fakeStore{posts: map[string]map[string]store.Post{}}
	dc := &fakeDiscord{guilds: []string{"g1"}, forums: map[string]string{"g1": "forum1"}}
	p := &Poster{URL: api.URL, Secret: "s", Store: st, Discord: dc,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	// The image that fails to load is left out.
	if !slices.Equal(dc.joins, []string{"t1 u-judge", "t1 u-editor"}) ||
		!slices.Equal(dc.files, []string{"t1 1-anger.webp"}) {
		t.Fatalf("joins %v, files %v", dc.joins, dc.files)
	}

	// Discord archives the post: the bot opens it again, and adds nobody
	// twice.
	dc.archived = map[string]bool{"t1": true}

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(dc.edits, []string{"t1 archived=false"}) || len(dc.joins) != 2 {
		t.Fatalf("edits %v, joins %v", dc.edits, dc.joins)
	}

	// New cards change the images of the first message.
	dc.archived = nil
	list[0].Images = []string{images.URL + "/bumpsy.webp"}

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(dc.files, []string{"t1 1-anger.webp", "t1 1-bumpsy.webp"}) {
		t.Fatalf("files %v", dc.files)
	}

	// A post from before the followers gets them once.
	post := st.posts["g1"]["r1"]
	post.Digest = Digest(list[0])
	st.posts["g1"]["r1"] = post

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if len(dc.joins) != 4 || len(dc.files) != 2 {
		t.Errorf("joins %v, files %v", dc.joins, dc.files)
	}
}
