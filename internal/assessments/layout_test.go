package assessments

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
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

// A post of the classic layout stays classic: Discord does not turn it into
// Components V2.
func TestExistingPostStaysClassic(t *testing.T) {
	var code atomic.Int32

	code.Store(http.StatusOK)

	images := imageServer(t, &code)

	e := newEnv(t)
	it := item("r1")
	it.Images = []string{images.URL + "/a.webp"}
	e.codex.items = []Item{it}
	e.once(t)

	// Make the post one of the classic layout, as the live ones are.
	post := e.st.posts["g1"]["r1"]
	parts := strings.Split(post.Digest, ":")
	parts[partBody] = hash(Body(it) + "\n" + it.Images[0] + "\n" + it.URL)
	post.Digest = strings.Join(parts, ":")
	e.st.posts["g1"]["r1"] = post

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("a classic post that is up to date: %d calls", e.dc.calls)
	}

	it.Answer = "A new text."
	e.codex.items = []Item{it}
	e.once(t)

	ed := e.dc.edited
	if len(ed) != 1 || *ed[0].Content == "" || ed[0].Flags != 0 || len(*ed[0].Components) != 1 ||
		!strings.HasPrefix(*ed[0].Content, "Status: ") {
		t.Fatalf("edited %+v", ed)
	}

	if _, ok := (*ed[0].Components)[0].(discordgo.ActionsRow); !ok {
		t.Errorf("components %v", *ed[0].Components)
	}

	if d := digestOf(e.st.posts["g1"]["r1"]); isV2(d[partBody]) {
		t.Errorf("digest %v", d)
	}

	// A classic post keeps its images when a download fails.
	code.Store(http.StatusInternalServerError)

	it.Answer = "Another text."
	e.codex.items = []Item{it}
	e.dc.reset()
	e.now = e.now.Add(time.Minute)
	e.once(t)

	if len(e.dc.edited) != 1 || e.dc.edited[0].Files != nil || e.dc.edited[0].Attachments != nil {
		t.Fatalf("edited %+v", e.dc.edited)
	}
}
