package assessments

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
		{"only an address", "", "https://x/s", "**Source:** <https://x/s>"},
		{
			"italic characters of the address",
			"S",
			"https://x/a_b*c~d",
			"**Source:** _[S](https://x/a%5Fb%2Ac%7Ed)_",
		},
	}

	for _, c := range cases {
		if got := sourceLine(Item{Source: c.source, SourceURL: c.url}, maxMessage); got != c.want {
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
		len(msg.Components) != 1 {
		t.Fatalf("message %+v", msg)
	}

	box, ok := msg.Components[0].(discordgo.Container)
	if !ok || len(box.Components) != 3 || box.AccentColor == nil || *box.AccentColor != 0x3b7dd8 {
		t.Fatalf("container %+v", msg.Components[0])
	}

	if _, ok := box.Components[0].(discordgo.TextDisplay); !ok {
		t.Errorf("first component %T", box.Components[0])
	}

	if _, ok := box.Components[1].(discordgo.ActionsRow); !ok {
		t.Errorf("second component %T", box.Components[1])
	}

	gal, ok := box.Components[2].(discordgo.MediaGallery)
	if !ok || len(gal.Items) != 2 || gal.Items[0].Media.URL != "attachment://1-a_b.webp" ||
		gal.Items[1].Media.URL != "attachment://2-c.webp" || msg.Files[0].Name != "1-a_b.webp" {
		t.Fatalf("gallery %+v files %v", box.Components[2], msg.Files[0].Name)
	}

	// A new text edits the message once, again as V2 with the images.
	e.dc.reset()
	it.Answer = "A new text."
	e.codex.items = []Item{it}
	e.once(t)

	ed := e.dc.edited
	if len(ed) != 1 || ed[0].Content != nil ||
		ed[0].Flags != discordgo.MessageFlagsIsComponentsV2 ||
		len(innerComponents(*ed[0].Components)) != 3 ||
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
	if len(ed) != 1 || e.dc.v2Tries != 1 || ed[0].Content != nil ||
		ed[0].Flags != discordgo.MessageFlagsIsComponentsV2 || len(innerComponents(*ed[0].Components)) != 3 ||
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

// A digest that starts with a hex digit is a classic post that nobody tried.
func TestLayoutMarksAreNoHexDigits(t *testing.T) {
	for _, c := range "0123456789abcdef" {
		if l := layoutOf(string(c) + "123"); l != layoutClassic {
			t.Errorf("%c: layout %v", c, l)
		}
	}

	for i := range 200 {
		h := hash(strings.Repeat("x", i))
		if layoutOf(h) != layoutClassic ||
			layoutOf(bodyPart(Item{Answer: h}, layoutClassic)) != layoutClassic {
			t.Fatalf("hash %s", h)
		}
	}

	it := item("r1")
	if layoutOf(bodyPart(it, layoutV2)) != layoutV2 ||
		layoutOf(bodyPart(it, layoutRefused)) != layoutRefused {
		t.Error("marks do not read back")
	}
}

// The fallback after a refusal sends the images again, with all their bytes.
func TestRefusedConversionSendsTheImagesAgain(t *testing.T) {
	var code atomic.Int32

	code.Store(http.StatusOK)

	images := imageServer(t, &code)

	e := newEnv(t)
	it := item("r1")
	it.Images = []string{images.URL + "/a.webp", images.URL + "/b.webp"}
	e.codex.items = []Item{it}
	e.once(t)
	classicPost(e, it)

	e.dc.v2Err = errBadRequest()
	e.dc.reset()
	e.once(t)

	// The refused try and the classic edit, 2 files each, 4 bytes each.
	if e.dc.v2Tries != 1 || len(e.dc.edited) != 1 || len(e.dc.edited[0].Files) != 2 ||
		!slices.Equal(e.dc.sizes, []int{4, 4, 4, 4}) || bodyLayout(e, "r1") != layoutRefused {
		t.Fatalf("sizes %v edited %+v", e.dc.sizes, e.dc.edited)
	}
}

// The edit that converts sends a content of null, and the edit of a V2 post
// leaves the content out. Discord answers 400 to a V2 message with content.
func TestV2EditsHaveNoContent(t *testing.T) {
	e := newEnv(t)
	it := item("r1")
	e.codex.items = []Item{it}
	e.once(t)
	classicPost(e, it)

	wire := func(s string) map[string]json.RawMessage {
		t.Helper()

		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}

		return m
	}

	e.dc.reset()
	e.once(t)

	if len(e.dc.wires) != 1 {
		t.Fatalf("wires %v", e.dc.wires)
	}

	conv := wire(e.dc.wires[0])
	if c, ok := conv["content"]; !ok || string(c) != "null" || string(conv["flags"]) != "32768" ||
		!strings.Contains(string(conv["allowed_mentions"]), "parse") {
		t.Errorf("conversion %s", e.dc.wires[0])
	}

	// The post is V2: the next edit leaves the content out.
	e.dc.reset()
	it.Answer = "A new text."
	e.codex.items = []Item{it}
	e.once(t)

	if len(e.dc.wires) != 1 {
		t.Fatalf("wires %v", e.dc.wires)
	}

	next := wire(e.dc.wires[0])
	if _, ok := next["content"]; ok || string(next["flags"]) != "32768" {
		t.Errorf("edit of a V2 post %s", e.dc.wires[0])
	}
}

// The conversion would drop the images that the message has while they do not
// load: it waits for the hourly retry, and goes out after one hour at the latest.
func TestConversionWaitsForImages(t *testing.T) {
	var code atomic.Int32

	code.Store(http.StatusOK)

	images := imageServer(t, &code)

	e := newEnv(t)
	it := item("r1")
	it.Images = []string{images.URL + "/a.webp"}
	e.codex.items = []Item{it}
	e.once(t)
	classicPost(e, it)

	code.Store(http.StatusInternalServerError)
	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("a conversion that drops the images: %d calls", e.dc.calls)
	}

	e.now = e.now.Add(30 * time.Minute)
	e.once(t)

	if e.dc.calls != 0 {
		t.Fatalf("calls within the hour: %d", e.dc.calls)
	}

	// The images load in time: the conversion keeps them.
	code.Store(http.StatusOK)

	e.now = e.now.Add(31 * time.Minute)
	e.once(t)

	if len(e.dc.edited) != 1 || len(e.dc.edited[0].Files) != 1 || bodyLayout(e, "r1") != layoutV2 {
		t.Fatalf("edited %+v", e.dc.edited)
	}

	// Images that stay down: after the hour the edit goes out without them.
	e2 := newEnv(t)
	e2.codex.items = []Item{it}
	code.Store(http.StatusOK)
	e2.once(t)
	classicPost(e2, it)

	code.Store(http.StatusInternalServerError)
	e2.dc.reset()
	e2.once(t)

	e2.now = e2.now.Add(imageRetry)
	e2.once(t)

	if len(e2.dc.edited) != 1 || len(e2.dc.edited[0].Files) != 0 ||
		bodyLayout(e2, "r1") != layoutV2 ||
		!strings.HasSuffix(digestOf(e2.st.posts["g1"]["r1"])[partBody], partialMark) {
		t.Fatalf("edited %+v digest %s", e2.dc.edited, e2.st.posts["g1"]["r1"].Digest)
	}
}

func TestAccentByState(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Item)
		want int
	}{
		{"waits", func(*Item) {}, 0x3b7dd8},
		{"approved", func(i *Item) { i.Approvals = 1 }, 0x1f9a9a},
		{"changes asked", func(i *Item) { i.Step = stepChanges; i.Approvals = 1 }, 0xe0a020},
		{"published", func(i *Item) { i.Outcome = "published" }, 0x2e9d4a},
		{"merged", func(i *Item) { i.Outcome = "merged" }, 0x2e9d4a},
		{"deleted", func(i *Item) { i.Outcome = "deleted" }, 0xd0453b},
		{"withdrawn", func(i *Item) { i.Outcome = "withdrawn" }, 0x888888},
		{"cancelled", func(i *Item) { i.Outcome = "cancelled" }, 0x888888},
	}

	for _, c := range cases {
		it := item("r1")
		c.mod(&it)

		if got := accent(it); got != c.want {
			t.Errorf("%s: %06x, want %06x", c.name, got, c.want)
		}
	}
}

// A change of state changes the color of the container: the post is edited once.
func TestStateChangeUpdatesTheColor(t *testing.T) {
	e := newEnv(t)
	it := item("r1")
	e.codex.items = []Item{it}
	e.once(t)

	e.dc.reset()
	it.Approvals = 1
	e.codex.items = []Item{it}
	e.once(t)

	if len(e.dc.edited) != 1 {
		t.Fatalf("edited %+v", e.dc.edited)
	}

	box, ok := (*e.dc.edited[0].Components)[0].(discordgo.Container)
	if !ok || box.AccentColor == nil || *box.AccentColor != 0x1f9a9a {
		t.Fatalf("container %+v", (*e.dc.edited[0].Components)[0])
	}

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls %d", e.dc.calls)
	}
}

func TestSources(t *testing.T) {
	two := []SourceLink{{"Press A", "https://x/a"}, {"Press [B]", "https://x/b"}}
	cases := []struct {
		name string
		it   Item
		want string
	}{
		{"two", Item{Sources: two, Source: "old"},
			"**Source:** _[Press A](https://x/a)_ • _[Press \\[B\\]](https://x/b)_"},
		{"no address", Item{Sources: []SourceLink{{"Press A", "https://x/a"}, {"Notes", ""}}},
			"**Source:** _[Press A](https://x/a)_ • _Notes_"},
		{"only an address", Item{Sources: []SourceLink{{"", "https://x/a"}}},
			"**Source:** <https://x/a>"},
		{
			"empty falls back",
			Item{Sources: []SourceLink{{"", ""}}, Source: "Press", SourceURL: "https://x/s"},
			"**Source:** _[Press](https://x/s)_",
		},
		{
			"bare address as text",
			Item{
				Sources: []SourceLink{
					{"https://x/a", ""},
					{"Press https://x/b", ""},
					{"Notes", ""},
				},
			},
			"**Source:** <https://x/a> • _[Press](https://x/b)_ • _Notes_",
		},
		{"missing falls back", Item{Source: "Press"}, "**Source:** _Press_"},
	}

	for i := range cases {
		c := &cases[i]

		if got := sourceLine(c.it, maxMessage); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	many := make([]SourceLink, 20)
	for i := range many {
		many[i] = SourceLink{"S", "https://x/s"}
	}

	if got := strings.Count(sourceLine(Item{Sources: many}, maxMessage), "_["); got != maxSources {
		t.Errorf("%d sources", got)
	}
}

func TestForumNames(t *testing.T) {
	for _, n := range []string{"codex-manager", "Codex Manager", "CODEX-MANAGER", "codex  manager"} {
		if !sameName(n, ForumName) {
			t.Errorf("%q is not the forum", n)
		}
	}

	for _, n := range []string{"codexmanager", "codex-manager-2", "assessments"} {
		if sameName(n, ForumName) {
			t.Errorf("%q is the forum", n)
		}
	}

	forum := func(id, name string) *discordgo.Channel {
		return &discordgo.Channel{ID: id, Name: name, Type: discordgo.ChannelTypeGuildForum}
	}

	e := newEnv(t)
	// The forum "Codex Manager" (id forum1).
	if f, ok, err := e.p.forum("g1"); err != nil || !ok || f.ID != "forum1" {
		t.Fatalf("manager forum: %v %v %v", f, ok, err)
	}

	// The old name is not looked for: a server with only "assessments" has none.
	e.dc.forums = map[string]string{}
	e.dc.more = []*discordgo.Channel{forum("old", "assessments")}

	if _, ok, err := e.p.forum("g1"); err != nil || ok {
		t.Fatalf("the old name: %v %v", ok, err)
	}

	// A text channel of that name is no forum.
	e.dc.more = []*discordgo.Channel{
		{ID: "t", Name: "codex-manager", Type: discordgo.ChannelTypeGuildText},
	}

	if _, ok, _ := e.p.forum("g1"); ok {
		t.Error("a text channel is a forum")
	}
}

// The poster logs the forum of a server once, and warns once when it has none.
func TestForumIsLoggedOnce(t *testing.T) {
	var logs strings.Builder

	e := newEnv(t)
	e.p.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	e.codex.items = items("r1")

	e.once(t)
	e.once(t)

	if n := strings.Count(logs.String(), "the forum of the posts"); n != 1 ||
		!strings.Contains(
			logs.String(),
			"level=INFO",
		) || !strings.Contains(logs.String(), "id=forum1") ||
		!strings.Contains(logs.String(), `forum="Codex Manager"`) {
		t.Fatalf("found: %d logs\n%s", n, logs.String())
	}

	// The forum goes away: one warning, not one for each run.
	logs.Reset()
	e.dc.forums = map[string]string{}
	e.once(t)
	e.once(t)
	e.once(t)

	if n := strings.Count(
		logs.String(),
		"no forum",
	); n != 1 ||
		!strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("missing: %d logs\n%s", n, logs.String())
	}

	// It comes back: logged again once.
	logs.Reset()
	e.dc.forums = map[string]string{"g1": "forum1"}
	e.once(t)
	e.once(t)

	if n := strings.Count(logs.String(), "the forum of the posts"); n != 1 {
		t.Fatalf("back: %d logs\n%s", n, logs.String())
	}
}

// The tag IDs belong to one forum. A post in another forum gets no tags, and
// the posts of the chosen forum keep theirs.
func TestPostOfAnotherForumGetsNoTags(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1", "r2")
	e.once(t)

	e.dc.parents = map[string]string{"t1": "mgr", "t2": "forum1"}
	e.dc.reset()

	a, b := item("r1"), item("r2")
	a.Approvals, b.Approvals = 1, 1
	e.codex.items = []Item{a, b}
	e.once(t)

	// t2 gets the tag of its forum. t1 is in the other forum: no tags, and its
	// digest keeps the old tag part, so that nothing retries it.
	if !slices.ContainsFunc(e.dc.edits, func(s string) bool {
		return strings.HasPrefix(s, "t2 ") && strings.Contains(s, "tag-1-approval")
	}) {
		t.Errorf("t2 has no tags: %v", e.dc.edits)
	}

	for _, s := range e.dc.edits {
		if strings.HasPrefix(s, "t1 ") && strings.Contains(s, "tags=") {
			t.Errorf("t1 got tags: %v", e.dc.edits)
		}
	}

	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls %d: %v", e.dc.calls, e.dc.edits)
	}
}

// Sources have a budget: the text of the ruling stays, no link is cut, and the
// line ends with the dots when a source was left out.
func TestSourcesNeverPushOutTheText(t *testing.T) {
	it := item("r1")
	it.Answer = strings.Repeat("The answer. ", 150)

	for i := range 8 {
		it.Sources = append(it.Sources, SourceLink{
			Text: strings.Repeat("Source ", 20) + strconv.Itoa(i),
			URL:  "https://example.com/" + strings.Repeat("path/", 20) + strconv.Itoa(i),
		})
	}

	for name, b := range map[string]string{"classic": Body(it), "v2": BodyV2(it)} {
		limit := maxMessage
		if name == "v2" {
			limit = maxTextV2
		}

		_, line, found := strings.Cut(b, "**Source:**")
		line = "**Source:**" + line
		if !found || len(b) > limit || !strings.HasPrefix(b, "Status: ") ||
			!strings.Contains(b, "The answer. ") ||
			!strings.HasSuffix(line, "…") ||
			len(line) > limit/4 {
			t.Fatalf("%s: %d bytes, source %q", name, len(b), line)
		}

		// Every link is whole: it ends with its number and a closing bracket.
		links := strings.Count(line, "](")
		if links == 0 || links >= len(it.Sources) || strings.Count(line, ")_") != links {
			t.Errorf("%s: %d links in %q", name, links, line)
		}
	}

	// A short list shows in full, with no dots.
	it.Sources = it.Sources[:1]

	if line := sourceLine(it, 500); strings.HasSuffix(line, "…") || !strings.HasSuffix(line, ")_") {
		t.Errorf("one source: %q", line)
	}

	// A first source that does not fit leaves only the dots.
	if line := sourceLine(it, 40); line != "**Source:** …" {
		t.Errorf("no room: %q", line)
	}
}

// The wire form of the first message: a container (type 17) with its accent,
// and a link button without an emoji (Discord draws its own link icon).
func TestContainerOnTheWire(t *testing.T) {
	b, err := json.Marshal(componentsV2(item("r1"), nil))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		`"type":17`, `"accent_color":` + strconv.Itoa(0x3b7dd8),
		`"label":"Open this record in the Codex Manager"`,
	} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("%s missing in %s", want, b)
		}
	}

	if bytes.Contains(b, []byte("emoji")) {
		t.Errorf("the button has an emoji: %s", b)
	}
}

// Discord does not make a masked link whose text is an address: such a source is
// the bare address in angle brackets, whatever shape Codex sends.
func TestSourceThatIsAnAddress(t *testing.T) {
	const u = "https://badpennypress.substack.com/p/issue-7"

	cases := []struct {
		name string
		src  SourceLink
		want string
	}{
		{"text is the url", SourceLink{u, u}, "<" + u + ">"},
		{"text in brackets", SourceLink{"[" + u + "]", u}, "<" + u + ">"},
		{
			"text without a scheme",
			SourceLink{"badpennypress.substack.com/p/issue-7", u},
			"<" + u + ">",
		},
		{"a domain", SourceLink{"badpennypress.substack.com", u}, "<" + u + ">"},
		{"www", SourceLink{"www.badpennypress.com/x", u}, "<" + u + ">"},
		{"another address", SourceLink{"http://other.example/x", u}, "<" + u + ">"},
		{"an address in the text", SourceLink{"see " + u, u}, "<" + u + ">"},
		{"text is empty", SourceLink{"", u}, "<" + u + ">"},
		{"address with no url", SourceLink{u, ""}, "<" + u + ">"},
		{
			"a title",
			SourceLink{"Movement Between Zones", u},
			"_[Movement Between Zones](" + u + ")_",
		},
		{"a version", SourceLink{"v1.2", u}, "_[v1.2](" + u + ")_"},
		{"no address", SourceLink{"Movement Between Zones", ""}, "_Movement Between Zones_"},
	}

	for i := range cases {
		c := &cases[i]

		if got := sourceItem2(c.src); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	// The case of the live post: a title and a bare address, as two sources.
	it := Item{Sources: []SourceLink{{"Movement Between Zones", "https://x/m"}, {u, u}}}

	want := "**Source:** _[Movement Between Zones](https://x/m)_ • <" + u + ">"
	if got := sourceLine(it, maxMessage); got != want {
		t.Errorf("live post: %q", got)
	}

	// The single source of an older Codex.
	if got := sourceLine(
		Item{Source: "Press", SourceURL: u},
		maxMessage,
	); got != "**Source:** _[Press]("+u+")_" {
		t.Errorf("one source: %q", got)
	}

	if got := sourceLine(Item{Source: u, SourceURL: u}, maxMessage); got != "**Source:** <"+u+">" {
		t.Errorf("one address: %q", got)
	}

	// Characters of the address stay as they are in angle brackets.
	if got := sourceItem("x", "https://x/a_b*c~d"); got != "_[x](https://x/a%5Fb%2Ac%7Ed)_" {
		t.Errorf("masked %q", got)
	}

	if got := sourceItem("x.com", "https://x/a_b*c~d"); got != "<https://x/a_b*c~d>" {
		t.Errorf("bare %q", got)
	}
}

func sourceItem2(s SourceLink) string {
	items := sourcesItems([]SourceLink{s})
	if len(items) != 1 {
		return ""
	}

	return items[0]
}
