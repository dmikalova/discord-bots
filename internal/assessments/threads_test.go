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

func TestWakeImages(t *testing.T) {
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
	if !slices.Equal(dc.files, []string{"t1 1-anger.webp"}) {
		t.Fatalf("files %v", dc.files)
	}

	// Discord archives the post: the bot opens it again.
	dc.archived = map[string]bool{"t1": true}

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(dc.edits, []string{"t1 archived=false"}) {
		t.Fatalf("edits %v", dc.edits)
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
}
