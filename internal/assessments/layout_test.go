package assessments

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

func TestSourceLine(t *testing.T) {
	cases := []struct {
		name, source, url, want string
	}{
		{
			"link",
			"Bad Penny Press: Issue #43 (2023-11-13)",
			"https://badpennypress.substack.com/p/issue-43",
			"**Source:** _[Bad Penny Press: Issue #43 (2023-11-13)](https://badpennypress.substack.com/p/issue-43)_",
		},
		{"no address", "Bad Penny Press", "", "**Source:** _Bad Penny Press_"},
		{"empty", "", "", ""},
		{
			"brackets escaped",
			"A [b] c_d",
			"https://x/s",
			`**Source:** _[A \[b\] c\_d](https://x/s)_`,
		},
		{"parens of the address", "S", "https://x/a(b)", "**Source:** _[S](https://x/a%28b%29)_"},
		{
			"address in the text",
			"Press <https://x/s>",
			"https://x/s",
			"**Source:** _[Press](https://x/s)_",
		},
		{"bare address", "Press https://x/s", "https://x/s", "**Source:** _[Press](https://x/s)_"},
		{
			"markdown link",
			"[Press](https://x/s)",
			"https://x/s",
			"**Source:** _[Press](https://x/s)_",
		},
		{"address only in the text", "Press https://x/s", "", "**Source:** _[Press](https://x/s)_"},
		{"not a web address", "Press", "javascript:x", "**Source:** _Press_"},
		{"only an address", "", "https://x/s", "**Source:** _[https://x/s](https://x/s)_"},
	}

	for _, c := range cases {
		if got := sourceLine(Item{Source: c.source, SourceURL: c.url}); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestBodyLayout(t *testing.T) {
	it := item("r1")
	it.Source, it.SourceURL = "Press", "https://x/s"

	want := "Status: ○○ **0 of 2 approvals**\n**Draft** · New Commentary\n\n**Card r1**\nText r1\n\n" +
		"**Source:** _[Press](https://x/s)_"
	if got := Body(it); got != want {
		t.Errorf("body %q", got)
	}

	// The V2 text has more room than a classic message.
	it.Answer = strings.Repeat("é", 3000)

	if b := BodyV2(it); len(b) <= maxMessage || len(b) > maxTextV2 || !strings.HasSuffix(b, "_") {
		t.Errorf("V2 body: %d bytes", len(b))
	}

	if b := Body(it); len(b) > maxMessage || !strings.HasSuffix(b, "_") {
		t.Errorf("classic body: %d bytes", len(b))
	}
}

// A new post is Components V2: the text, the button, then the gallery of the
// attached images.
func TestNewPostIsV2(t *testing.T) {
	var code atomic.Int32

	code.Store(http.StatusOK)

	images := imageServer(t, &code)

	e := newEnv(t)
	it := item("r1")
	it.Images = []string{images.URL + "/a b.webp", images.URL + "/c.webp"}
	e.codex.items = []Item{it}
	e.once(t)

	msg := e.dc.starts[0]
	if msg.Content != "" || msg.Flags != discordgo.MessageFlagsIsComponentsV2 ||
		len(msg.Files) != 2 ||
		len(msg.Components) != 3 {
		t.Fatalf("message %+v", msg)
	}

	if _, ok := msg.Components[0].(discordgo.TextDisplay); !ok {
		t.Errorf("first component %T", msg.Components[0])
	}

	if _, ok := msg.Components[1].(discordgo.ActionsRow); !ok {
		t.Errorf("second component %T", msg.Components[1])
	}

	gal, ok := msg.Components[2].(discordgo.MediaGallery)
	if !ok || len(gal.Items) != 2 || gal.Items[0].Media.URL != "attachment://1-a_b.webp" ||
		gal.Items[1].Media.URL != "attachment://2-c.webp" || msg.Files[0].Name != "1-a_b.webp" {
		t.Fatalf("gallery %+v files %v", msg.Components[2], msg.Files[0].Name)
	}

	// A new text edits the message once, again as V2 with the images.
	e.dc.reset()
	it.Answer = "A new text."
	e.codex.items = []Item{it}
	e.once(t)

	ed := e.dc.edited
	if len(ed) != 1 || *ed[0].Content != "" ||
		ed[0].Flags != discordgo.MessageFlagsIsComponentsV2 ||
		len(*ed[0].Components) != 3 ||
		len(ed[0].Files) != 2 ||
		!strings.Contains(editText(ed[0]), "A new text.") {
		t.Fatalf("edited %+v", ed)
	}

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls %d", e.dc.calls)
	}
}

// classicPost turns the post of a ruling into one of the classic layout that
// the bot did not try to convert, as the live ones are.
func classicPost(e *env, it Item) {
	post := e.st.posts["g1"][it.ID]
	parts := strings.Split(post.Digest, ":")
	parts[partBody] = bodyPart(it, layoutClassic)
	post.Digest = strings.Join(parts, ":")
	e.st.posts["g1"][it.ID] = post
}

func errBadRequest() error {
	return &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusBadRequest}}
}

func bodyLayout(e *env, id string) layout {
	return layoutOf(digestOf(e.st.posts["g1"][id])[partBody])
}

// An open classic post gets one try to become V2, and then costs nothing.
func TestOpenClassicPostConverts(t *testing.T) {
	var code atomic.Int32

	code.Store(http.StatusOK)

	images := imageServer(t, &code)

	e := newEnv(t)
	it := item("r1")
	it.Images = []string{images.URL + "/a.webp"}
	e.codex.items = []Item{it}
	e.once(t)
	classicPost(e, it)

	e.dc.reset()
	e.once(t)

	ed := e.dc.edited
	if len(ed) != 1 || e.dc.v2Tries != 1 || *ed[0].Content != "" ||
		ed[0].Flags != discordgo.MessageFlagsIsComponentsV2 || len(*ed[0].Components) != 3 ||
		len(ed[0].Files) != 1 || ed[0].Attachments == nil || bodyLayout(e, "r1") != layoutV2 {
		t.Fatalf("edited %+v tries %d", ed, e.dc.v2Tries)
	}

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls after the conversion: %d", e.dc.calls)
	}
}

// When Discord refuses, the same run edits the classic message, and the post
// is never tried again.
func TestRefusedConversionFallsBack(t *testing.T) {
	e := newEnv(t)
	it := item("r1")
	e.codex.items = []Item{it}
	e.once(t)
	classicPost(e, it)

	e.dc.v2Err = errBadRequest()
	e.dc.reset()
	e.once(t)

	ed := e.dc.edited
	if e.dc.v2Tries != 1 || len(ed) != 1 || ed[0].Flags != 0 ||
		!strings.HasPrefix(*ed[0].Content, "Status: ") ||
		len(*ed[0].Components) != 1 ||
		bodyLayout(e, "r1") != layoutRefused {
		t.Fatalf("edited %+v tries %d layout %v", ed, e.dc.v2Tries, bodyLayout(e, "r1"))
	}

	// Never again: no call for an unchanged post, and a new text is a classic edit.
	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 || e.dc.v2Tries != 0 {
		t.Fatalf("calls %d tries %d", e.dc.calls, e.dc.v2Tries)
	}

	it.Answer = "A new text."
	e.codex.items = []Item{it}
	e.once(t)

	if e.dc.v2Tries != 0 || len(e.dc.edited) != 1 || e.dc.edited[0].Flags != 0 ||
		!strings.Contains(
			*e.dc.edited[0].Content,
			"A new text.",
		) || bodyLayout(e, "r1") != layoutRefused {
		t.Fatalf("edited %+v tries %d", e.dc.edited, e.dc.v2Tries)
	}
}

// Another failure is no refusal: the post is tried again later.
func TestFailedConversionIsNotARefusal(t *testing.T) {
	e := newEnv(t)
	it := item("r1")
	e.codex.items = []Item{it}
	e.once(t)
	classicPost(e, it)

	e.dc.v2Err = &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusInternalServerError},
	}
	_ = e.p.Once(t.Context())

	if bodyLayout(e, "r1") != layoutClassic || e.dc.v2Tries != 1 {
		t.Fatalf("layout %v tries %d", bodyLayout(e, "r1"), e.dc.v2Tries)
	}
}

// A classic post of a ruling that ended is not converted by itself: an
// unchanged one costs no call, and an edit that it needs tries the conversion.
func TestEndedClassicPostConvertsOnEdit(t *testing.T) {
	e := newEnv(t)
	it := item("r1")
	it.Outcome = "published"

	d := wantDigest(it, nil, nil, layoutClassic)
	post := store.Post{
		RulingID: "r1", ThreadID: "t1", Format: FormatFinal - 1, Digest: strings.Join(d[:], ":"),
	}

	res, err := e.p.align(t.Context(), "g1", nil, post, it, nil, false)
	if err != nil || res.Touched || e.dc.calls != 0 {
		t.Fatalf("an unchanged ended post: %+v %v calls %d", res, err, e.dc.calls)
	}

	it.Answer = "A new text."
	res, err = e.p.align(t.Context(), "g1", nil, post, it, nil, false)

	if err != nil || e.dc.v2Tries != 1 || len(e.dc.edited) != 1 ||
		layoutOf(digestOf(res.Post)[partBody]) != layoutV2 {
		t.Fatalf("edited %+v tries %d: %v", e.dc.edited, e.dc.v2Tries, err)
	}
}
