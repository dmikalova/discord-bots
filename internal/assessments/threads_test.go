package assessments

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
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

	e := newEnv(t)
	list := items("r1")
	list[0].Images = []string{images.URL + "/anger.webp", images.URL + "/missing.webp"}
	e.codex.items = list

	e.once(t)

	// The image that fails to load is left out.
	if !slices.Equal(e.dc.joins, []string{"t1 u-judge", "t1 u-editor"}) ||
		!slices.Equal(e.dc.files, []string{"t1 1-anger.webp"}) {
		t.Fatalf("joins %v, files %v", e.dc.joins, e.dc.files)
	}

	// Discord archives the post: the bot opens it again, and adds nobody
	// twice.
	e.dc.archived = map[string]bool{"t1": true}
	e.dc.reset()
	e.once(t)

	if !slices.Equal(e.dc.edits, []string{"t1 archived=false"}) || len(e.dc.joins) != 0 {
		t.Fatalf("edits %v, joins %v", e.dc.edits, e.dc.joins)
	}

	// New cards change the images of the first message.
	e.dc.archived = nil
	list[0].Images = []string{images.URL + "/bumpsy.webp"}
	e.dc.reset()
	e.once(t)

	if !slices.Equal(e.dc.files, []string{"t1 1-bumpsy.webp"}) {
		t.Fatalf("files %v", e.dc.files)
	}

	// A new judge or editor is added once.
	e.dc.reset()

	saved := followers
	followers = append(slices.Clone(saved), "u-new")

	t.Cleanup(func() { followers = saved })

	e.once(t)

	if len(e.dc.joins) != 3 {
		t.Errorf("joins %v", e.dc.joins)
	}
}
