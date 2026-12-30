package assessments

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

type fakeStore struct {
	posts map[string]map[string]store.Post
	// reads counts the calls of Posts.
	reads int
}

func (f *fakeStore) Posts(_ context.Context, g string) (map[string]store.Post, error) {
	f.reads++

	out := map[string]store.Post{}
	maps.Copy(out, f.posts[g])

	return out, nil
}

func (f *fakeStore) SavePost(_ context.Context, g string, p store.Post) error {
	if f.posts[g] == nil {
		f.posts[g] = map[string]store.Post{}
	}

	f.posts[g][p.RulingID] = p

	return nil
}

// fakeDiscord records the calls that change something in Discord.
type fakeDiscord struct {
	guilds []string
	forums map[string]string
	// tags are the available tags of each forum by forum ID.
	tags map[string][]discordgo.ForumTag
	// tagErr fails each change of the forum tags.
	tagErr error
	n      int
	msgs   int
	// calls counts each call that changes something.
	calls   int
	started []string
	// startTags are the applied tags of each started post.
	startTags [][]string
	starts    []*discordgo.MessageSend
	// sent are the first lines of the messages, sentFull the whole messages.
	sent     []string
	sentFull []string
	deleted  []string
	// edits are the channel edits as text.
	edits []string
	// bodies records each edit of a message as "channel/id first line".
	bodies []string
	edited []*discordgo.MessageEdit
	pins   []string
	// noPin fails each pin, as a bot without the Pin Messages permission.
	noPin bool
	// reacts records each removal of a reaction as "channel emoji user".
	reacts []string
	// joins records each follower add as "thread user".
	joins []string
	// archived are the threads that Discord archived.
	archived map[string]bool
	// files records the attachment names of each new or edited first
	// message.
	files []string
	// editErr fails the edits of a channel by its ID, bodyErr the edits of the
	// messages of a channel, sendErr the new messages of a channel and reactErr
	// each removal of a reaction.
	editErr, bodyErr, sendErr, archiveErr map[string]error
	// v2Err fails each edit that sets the V2 flag, and v2Tries counts them.
	// more are channels that GuildChannels lists besides the forum.
	more []*discordgo.Channel
	// parents gives the ParentID of an active thread by its ID.
	parents map[string]string
	v2Err   error
	v2Tries int
	// wires are the JSON payloads of the edits, sizes the bytes that each file
	// sent: a reader that a first send drained sends 0.
	wires []string
	sizes []int
	// locked are the threads that a moderator locked, as Channel tells.
	locked map[string]bool
	// strict makes the second reaction removal and the second member add of a
	// run fail with a 429 unless they ask to wait. addErr fails each member
	// add, activeErr the list of the active threads, msgErr the edits of a
	// message by "channel/id".
	strict            bool
	adds, removals    int
	addErr, activeErr error
	msgErr            map[string]error
	reactErr          error
}

// limitHit tells whether a call gets a 429: with strict limits every call after
// the first one of its kind does, unless it asks to wait for the limit.
func (f *fakeDiscord) limitHit(n int, opts []discordgo.RequestOption) error {
	cfg := &discordgo.RequestConfig{}
	for _, o := range opts {
		o(cfg)
	}

	if f.strict && n > 1 && !cfg.ShouldRetryOnRateLimit {
		return errLimit(time.Minute)
	}

	return nil
}

func (f *fakeDiscord) ThreadMemberAdd(th, user string, opts ...discordgo.RequestOption) error {
	f.adds++

	if err := f.limitHit(f.adds, opts); err != nil {
		return err
	}

	if f.addErr != nil {
		return f.addErr
	}

	f.joins = append(f.joins, th+" "+user)

	return nil
}

func (f *fakeDiscord) GuildThreadsActive(
	_ string, _ ...discordgo.RequestOption,
) (*discordgo.ThreadsList, error) {
	if f.activeErr != nil {
		return nil, f.activeErr
	}

	out := &discordgo.ThreadsList{}

	for i := 1; i <= f.n; i++ {
		if id := fmt.Sprintf("t%d", i); !f.archived[id] {
			out.Threads = append(out.Threads, &discordgo.Channel{ID: id, ParentID: f.parents[id]})
		}
	}

	return out, nil
}

func (f *fakeDiscord) recordFiles(ch string, files []*discordgo.File) {
	for _, file := range files {
		f.files = append(f.files, ch+" "+file.Name)
	}
}

func (f *fakeDiscord) MessageReactionsRemoveEmoji(
	ch, _, e string, opts ...discordgo.RequestOption,
) error {
	f.calls++
	f.removals++

	if err := f.limitHit(f.removals, opts); err != nil {
		return err
	}

	f.reacts = append(f.reacts, ch+" "+e)

	return f.reactErr
}

func (f *fakeDiscord) Channel(id string, _ ...discordgo.RequestOption) (*discordgo.Channel, error) {
	return &discordgo.Channel{
		ID:             id,
		ThreadMetadata: &discordgo.ThreadMetadata{Locked: f.locked[id]},
	}, nil
}

func (f *fakeDiscord) ChannelMessageDelete(ch, id string, _ ...discordgo.RequestOption) error {
	f.calls++
	f.deleted = append(f.deleted, ch+"/"+id)

	return nil
}

func (f *fakeDiscord) ChannelMessageEditComplex(
	m *discordgo.MessageEdit, _ ...discordgo.RequestOption,
) (*discordgo.Message, error) {
	f.drain(m.Files)

	if wire, err := json.Marshal(m); err == nil {
		f.wires = append(f.wires, string(wire))
	}

	if err := f.bodyErr[m.Channel]; err != nil {
		return nil, err
	}

	if err := f.msgErr[m.Channel+"/"+m.ID]; err != nil {
		return nil, err
	}

	if m.Flags&discordgo.MessageFlagsIsComponentsV2 != 0 {
		f.v2Tries++

		if f.v2Err != nil {
			return nil, f.v2Err
		}
	}

	f.calls++

	if m.AllowedMentions == nil || len(m.AllowedMentions.Parse) != 0 {
		return nil, fmt.Errorf("an edit may mention people")
	}

	f.bodies = append(f.bodies, m.Channel+"/"+m.ID+" "+strings.SplitN(editText(m), "\n", 2)[0])
	f.edited = append(f.edited, m)
	f.recordFiles(m.Channel, m.Files)

	if m.Attachments != nil && len(*m.Attachments) != len(m.Files) {
		return nil, fmt.Errorf("an edit keeps the old images")
	}

	return &discordgo.Message{ID: m.ID}, nil
}

func (f *fakeDiscord) ChannelMessagePin(ch, id string, _ ...discordgo.RequestOption) error {
	f.calls++

	if f.noPin {
		return fmt.Errorf("missing permissions")
	}

	f.pins = append(f.pins, ch+"/"+id)

	return nil
}

func (f *fakeDiscord) UserGuilds(
	_ int, _, _ string, _ bool, _ ...discordgo.RequestOption,
) ([]*discordgo.UserGuild, error) {
	out := make([]*discordgo.UserGuild, 0, len(f.guilds))
	for _, g := range f.guilds {
		out = append(out, &discordgo.UserGuild{ID: g, Name: "Server " + g})
	}

	return out, nil
}

func (f *fakeDiscord) GuildChannels(
	g string,
	_ ...discordgo.RequestOption,
) ([]*discordgo.Channel, error) {
	out := []*discordgo.Channel{{ID: "text", Name: ForumName, Type: discordgo.ChannelTypeGuildText}}
	if id, ok := f.forums[g]; ok {
		out = append(out, &discordgo.Channel{
			ID: id, Name: "Assessments", Type: discordgo.ChannelTypeGuildForum,
			AvailableTags: f.tags[id],
		})
	}

	return append(out, f.more...), nil
}

func (f *fakeDiscord) ForumThreadStartComplex(
	ch string, th *discordgo.ThreadStart, m *discordgo.MessageSend, _ ...discordgo.RequestOption,
) (*discordgo.Channel, error) {
	f.calls++
	f.n++
	f.started = append(f.started, ch+" "+th.Name)
	f.startTags = append(f.startTags, th.AppliedTags)
	f.starts = append(f.starts, m)
	f.recordFiles(fmt.Sprintf("t%d", f.n), m.Files)

	if m.AllowedMentions == nil || len(m.AllowedMentions.Parse) != 0 {
		return nil, fmt.Errorf("a post may mention people")
	}

	return &discordgo.Channel{ID: fmt.Sprintf("t%d", f.n)}, nil
}

func (f *fakeDiscord) ChannelMessageSendComplex(
	ch string, m *discordgo.MessageSend, _ ...discordgo.RequestOption,
) (*discordgo.Message, error) {
	if err := f.sendErr[ch]; err != nil {
		return nil, err
	}

	f.calls++
	f.msgs++
	f.sent = append(f.sent, ch+" "+strings.SplitN(m.Content, "\n", 2)[0])
	f.sentFull = append(f.sentFull, ch+" "+m.Content)

	return &discordgo.Message{ID: fmt.Sprintf("m%d", f.msgs)}, nil
}

func (f *fakeDiscord) ChannelEditComplex(
	ch string, e *discordgo.ChannelEdit, _ ...discordgo.RequestOption,
) (*discordgo.Channel, error) {
	if err := f.editErr[ch]; err != nil {
		return nil, err
	}

	if e.Archived != nil && *e.Archived {
		if err := f.archiveErr[ch]; err != nil {
			return nil, err
		}
	}

	f.calls++

	if e.AvailableTags != nil {
		if f.tagErr != nil {
			return nil, f.tagErr
		}

		list := slices.Clone(*e.AvailableTags)
		for i := range list {
			if list[i].ID == "" {
				list[i].ID = "tag-" + strings.ReplaceAll(list[i].Name, " ", "-")
			}
		}

		if f.tags == nil {
			f.tags = map[string][]discordgo.ForumTag{}
		}

		f.tags[ch] = list

		return &discordgo.Channel{ID: ch, AvailableTags: list}, nil
	}

	var parts []string
	if e.Name != "" {
		parts = append(parts, "name="+e.Name)
	}

	if e.Archived != nil {
		parts = append(parts, fmt.Sprintf("archived=%v", *e.Archived))
	}

	if e.Locked != nil {
		parts = append(parts, fmt.Sprintf("locked=%v", *e.Locked))
	}

	if e.AppliedTags != nil {
		parts = append(parts, fmt.Sprintf("tags=%v", *e.AppliedTags))
	}

	f.edits = append(f.edits, ch+" "+strings.Join(parts, " "))

	return &discordgo.Channel{}, nil
}

// reset forgets what the fake recorded.
func (f *fakeDiscord) reset() {
	f.started, f.startTags, f.starts, f.sent, f.sentFull, f.deleted = nil, nil, nil, nil, nil, nil
	f.edits, f.bodies, f.edited, f.pins, f.reacts, f.joins, f.files = nil, nil, nil, nil, nil, nil, nil
	f.calls, f.adds, f.removals, f.v2Tries = 0, 0, 0, 0
	f.wires, f.sizes = nil, nil
}

// item is a waiting ruling.
func item(id string) Item {
	return Item{
		ID:          id,
		Change:      "new",
		Title:       "Card " + id,
		Label:       "New Commentary",
		StatusLabel: "Draft",
		Step:        stepJudge,
		Needed:      2,
		Answer:      "Text " + id,
		Revision:    1,
		Revisions:   1,
		URL:         "https://codex.keyforge.cards/rulings/review/" + id,
	}
}

func items(ids ...string) []Item {
	out := make([]Item, 0, len(ids))
	for _, id := range ids {
		out = append(out, item(id))
	}

	return out
}

// ended makes the ended ruling of a waiting one.
func ended(it Item, outcome string) Item {
	it.Outcome, it.StatusLabel, it.Step = outcome, "Published", ""

	return it
}

// fakeCodex answers like the Codex bot API.
type fakeCodex struct {
	items []Item
	// ended answers for each ruling of the open and legacy lists that does not
	// wait.
	ended   map[string]Item
	on      []string
	last    request
	lastRaw string
	hits    int
	srv     *httptest.Server
}

func newCodex(t *testing.T, on ...string) *fakeCodex {
	t.Helper()

	c := &fakeCodex{on: on, ended: map[string]Item{}}

	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer s" {
			http.Error(w, "no", http.StatusUnauthorized)

			return
		}

		raw, _ := io.ReadAll(r.Body)
		c.lastRaw = string(raw)

		c.last = request{}
		if err := json.Unmarshal(raw, &c.last); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)

			return
		}

		c.hits++

		out := map[string]Item{}

		for _, id := range append(slices.Clone(c.last.Open), c.last.Legacy...) {
			if slices.ContainsFunc(c.items, func(it Item) bool { return it.ID == id }) {
				continue
			}

			if e, ok := c.ended[id]; ok {
				out[id] = e
			}
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"servers": c.on, "items": c.items, "ended": out, "followers": followers,
		})
	}))
	t.Cleanup(c.srv.Close)

	return c
}

// followers are the judges and editors that the fake Codex API sends.
var followers = []string{"u-judge", "u-editor"}

type env struct {
	codex *fakeCodex
	st    *fakeStore
	dc    *fakeDiscord
	p     *Poster
	now   time.Time
}

// newEnv makes a poster for the server g1 with a forum that has all tags.
func newEnv(t *testing.T) *env {
	t.Helper()

	e := &env{
		codex: newCodex(t, "g1"),
		st:    &fakeStore{posts: map[string]map[string]store.Post{}},
		dc: &fakeDiscord{
			guilds: []string{"g1"}, forums: map[string]string{"g1": "forum1"},
			editErr: map[string]error{},
		},
		now: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC),
	}

	for _, n := range TagNames {
		e.dc.tags = map[string][]discordgo.ForumTag{"forum1": append(
			e.dc.tags["forum1"],
			discordgo.ForumTag{ID: "tag-" + strings.ReplaceAll(n, " ", "-"), Name: n},
		)}
	}

	e.p = &Poster{
		URL: e.codex.srv.URL, Secret: "s", Store: e.st, Discord: e.dc,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		now: func() time.Time { return e.now },
	}

	return e
}

func (e *env) once(t *testing.T) {
	t.Helper()

	if err := e.p.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCreate(t *testing.T) {
	e := newEnv(t)
	it := item("r1")
	it.Change, it.Approvals, it.Revisions = "edit", 1, 3
	it.Label, it.Approvers, it.Author = "Edit Commentary", []string{"Alice"}, "Carol"
	it.Note, it.NoteAuthor = "the open note", "dmikalova"
	it.Asks = []Ask{{Name: "Bob", Note: "his note"}}
	it.Similar, it.SimilarURL = 92, "https://x/similar"
	it.Source, it.SourceURL = "Bad Penny Press", "https://x/9"
	it.Question, it.Answer = "Q?", "A b."
	it.AnswerDiff = []DiffPart{{"=", "A "}, {"-", "a"}, {"+", "b."}}
	it.Images = nil
	e.codex.items = []Item{it}

	e.once(t)

	if len(e.dc.started) != 1 || e.dc.started[0] != "forum1 ☑️ Edit: Card r1" {
		t.Fatalf("started %v", e.dc.started)
	}

	want := "Status: ●○ **1 of 2 approvals** · 3 revisions · approved by Alice\n" +
		"> **dmikalova:** the open note\n" +
		"⚠️ **Bob asked for changes:** his note\n" +
		"Another record has 92% the same words: <https://x/similar>\n" +
		"**Draft** · Edit Commentary\n\n**Card r1**\n**Q:** Q?\n**A:** A b.\n\n" +
		"**Source:** _[Bad Penny Press](https://x/9)_"

	msg := e.dc.starts[0]
	// The first message is Components V2: no content, the text, then the button.
	if msg.Content != "" || msg.Flags != discordgo.MessageFlagsIsComponentsV2 {
		t.Errorf("content %q flags %d", msg.Content, msg.Flags)
	}

	// One container with the accent of the state (one approval: teal).
	box, ok := msg.Components[0].(discordgo.Container)
	if len(msg.Components) != 1 || !ok || len(box.Components) != 2 || box.AccentColor == nil ||
		*box.AccentColor != 0x1f9a9a {
		t.Fatalf("components %v", msg.Components)
	}

	text, ok := box.Components[0].(discordgo.TextDisplay)
	if !ok || text.Content != want {
		t.Errorf("first message:\n%s\nwant:\n%s", text.Content, want)
	}

	row, ok := box.Components[1].(discordgo.ActionsRow)
	if !ok || len(row.Components) != 1 {
		t.Fatalf("components %v", msg.Components)
	}

	btn, ok := row.Components[0].(discordgo.Button)
	if !ok || btn.Style != discordgo.LinkButton ||
		btn.Label != "Open this record in the Codex Manager" ||
		btn.Emoji == nil ||
		btn.Emoji.Name != "⚙️" ||
		btn.URL != it.URL ||
		btn.CustomID != "" {
		t.Errorf("button %+v", btn)
	}

	// Edit and 1 approval tags, both ahead of the post.
	if !slices.Equal(e.dc.startTags[0], []string{"tag-Edit", "tag-1-approval"}) {
		t.Errorf("tags %v", e.dc.startTags)
	}

	// The diff message, the pin and the followers.
	if len(e.dc.sentFull) != 1 ||
		!strings.HasPrefix(e.dc.sentFull[0], "t1 **Changes from the published text**\n") {
		t.Errorf("sent %v", e.dc.sentFull)
	}

	if !slices.Equal(e.dc.pins, []string{"t1/t1"}) || !slices.Equal(e.dc.joins, []string{
		"t1 u-judge", "t1 u-editor",
	}) {
		t.Errorf("pins %v joins %v", e.dc.pins, e.dc.joins)
	}

	post := e.st.posts["g1"]["r1"]
	if !post.Open || post.ThreadID != "t1" || post.Format != FormatVersion || post.DiffID != "m1" ||
		!post.Pinned || post.Revision != 1 {
		t.Errorf("post %+v", post)
	}

	// An unchanged post costs no call to Discord.
	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls for an unchanged post: %d", e.dc.calls)
	}

	// Codex got the post.
	if len(e.codex.last.Posts) != 1 || e.codex.last.Posts[0] != (postRef{
		RulingID: "r1", GuildID: "g1", ThreadID: "t1", Open: true,
	}) || !slices.Equal(e.codex.last.Open, []string{"r1"}) {
		t.Errorf("request %s", e.codex.lastRaw)
	}
}

func TestRevisions(t *testing.T) {
	e := newEnv(t)
	it := item("r1")
	it.Change, it.Author = "edit", "Carol"
	it.AnswerDiff = []DiffPart{{"=", "Text "}, {"-", "r1"}, {"+", "r1b"}}
	e.codex.items = []Item{it}
	e.once(t)

	// Revision 2: a note, an edited diff message, no new diff message.
	e.dc.reset()

	it.Revision = 2
	it.AnswerDiff = []DiffPart{{"=", "Text "}, {"-", "r1"}, {"+", "r1c"}}
	e.codex.items = []Item{it}
	e.once(t)

	link := "https://discord.com/channels/g1/t1/t1"
	if !slices.Equal(e.dc.sent, []string{"t1 [Revision 2 by Carol is up.](<" + link + ">)"}) ||
		len(e.dc.bodies) != 1 ||
		!strings.HasPrefix(e.dc.bodies[0], "t1/m1 **Changes from the published text**") ||
		len(e.dc.deleted) != 0 {
		t.Fatalf("revision 2: sent %v bodies %v deleted %v", e.dc.sent, e.dc.bodies, e.dc.deleted)
	}

	if e.st.posts["g1"]["r1"].NoteID == "" || e.st.posts["g1"]["r1"].DiffID != "m1" {
		t.Errorf("post %+v", e.st.posts["g1"]["r1"])
	}

	oldNote := e.st.posts["g1"]["r1"].NoteID

	// Revision 3 with no diff: the new note replaces the old one, and the diff
	// message goes.
	e.dc.reset()

	it.Revision, it.AnswerDiff = 3, nil
	e.codex.items = []Item{it}
	e.once(t)

	if len(e.dc.sent) != 1 || !strings.Contains(e.dc.sent[0], "Revision 3") ||
		!slices.Equal(e.dc.deleted, []string{"t1/m1", "t1/" + oldNote}) &&
			!slices.Equal(e.dc.deleted, []string{"t1/" + oldNote, "t1/m1"}) {
		t.Fatalf("revision 3: sent %v deleted %v", e.dc.sent, e.dc.deleted)
	}

	if post := e.st.posts["g1"]["r1"]; post.DiffID != "" || post.NoteID == oldNote {
		t.Errorf("post %+v", post)
	}

	// Revision 4 with a diff again: a new diff message.
	e.dc.reset()

	it.Revision = 4
	it.AnswerDiff = []DiffPart{{"=", "Text "}, {"-", "r1"}, {"+", "r1d"}}
	e.codex.items = []Item{it}
	e.once(t)

	if e.st.posts["g1"]["r1"].DiffID == "" || len(e.dc.sent) != 2 {
		t.Errorf("revision 4: sent %v post %+v", e.dc.sent, e.st.posts["g1"]["r1"])
	}
}

func TestChangesAskedStaysOpen(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	it := item("r1")
	it.Step = stepChanges
	it.Asks = []Ask{{Name: "Bob", Note: "fix"}}
	e.codex.items = []Item{it}
	e.dc.reset()
	e.once(t)

	if !slices.Equal(
		e.dc.edits,
		[]string{"t1 name=↩️ New: Card r1 tags=[tag-New tag-Changes-asked]"},
	) ||
		!e.st.posts["g1"]["r1"].Open ||
		len(e.dc.deleted) != 0 {
		t.Fatalf("edits %v post %+v", e.dc.edits, e.st.posts["g1"]["r1"])
	}

	if !strings.HasPrefix(e.dc.edited[0].Channel, "t1") ||
		!strings.HasPrefix(editText(e.dc.edited[0]), "Status: ○○ **↩️ Changes asked**\n") {
		t.Errorf("edited %q", editText(e.dc.edited[0]))
	}
}

func TestClose(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1", "r2")
	e.once(t)

	// r1 is published: rename, tags, a note, archived and not locked.
	e.codex.ended["r1"] = ended(item("r1"), "published")
	e.codex.items = items("r2")
	e.dc.reset()
	e.once(t)

	if !slices.Equal(e.dc.edits, []string{
		"t1 name=✅ Published: Card r1 tags=[tag-New tag-Published]",
		"t1 archived=true",
	}) || !slices.Equal(e.dc.sent, []string{"t1 This ruling has been published."}) {
		t.Fatalf("close: edits %v sent %v", e.dc.edits, e.dc.sent)
	}

	for _, ed := range e.dc.edits {
		if strings.Contains(ed, "locked=true") {
			t.Errorf("a closed post is locked: %s", ed)
		}
	}

	if post := e.st.posts["g1"]["r1"]; post.Open || post.Format != FormatVersion {
		t.Errorf("post %+v", post)
	}

	// The outcomes name the title.
	for outcome, title := range map[string]string{
		"merged": "✅ Merged: Card r2", "deleted": "✅ Deleted: Card r2",
		"withdrawn": "✅ Withdrawn: Card r2", "cancelled": "🗑️ Cancelled: Card r2",
	} {
		if got := Title(ended(item("r2"), outcome)); got != title {
			t.Errorf("%s title %q, want %q", outcome, got, title)
		}
	}

	// r1 waits again: a new thread, the old row is replaced, no reopen.
	e.codex.items = items("r1", "r2")
	e.dc.reset()
	e.once(t)

	post := e.st.posts["g1"]["r1"]
	if !slices.Equal(e.dc.started, []string{"forum1 ✏️ New: Card r1"}) || post.ThreadID != "t3" ||
		!post.Open || len(e.dc.edits) != 0 {
		t.Fatalf("returning ruling: started %v post %+v edits %v", e.dc.started, post, e.dc.edits)
	}

	e.once(t) // the request of the next run reports the new thread

	if !slices.Contains(e.codex.last.Posts, postRef{
		RulingID: "r1", GuildID: "g1", ThreadID: "t3", Open: true,
	}) {
		t.Errorf("posts %v", e.codex.last.Posts)
	}
}

func TestCloseWithoutEnded(t *testing.T) {
	// A Codex that does not send the ended ruling: the post still closes.
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	e.codex.items = nil
	e.dc.reset()
	e.once(t)

	if !slices.Equal(e.dc.edits, []string{"t1 archived=true"}) || e.st.posts["g1"]["r1"].Open {
		t.Errorf("edits %v post %+v", e.dc.edits, e.st.posts["g1"]["r1"])
	}
}

func TestMaxOpen(t *testing.T) {
	e := newEnv(t)

	var list []Item
	for i := range 8 {
		list = append(list, item(fmt.Sprintf("r%d", i)))
	}

	e.codex.items = list
	e.once(t)

	if len(e.dc.started) != MaxOpen || MaxOpen != 5 {
		t.Fatalf("started %v", e.dc.started)
	}

	// One closes: the free place goes to the next ruling.
	e.codex.items = list[1:]
	e.codex.ended["r0"] = ended(list[0], "published")
	e.dc.reset()
	e.once(t)

	if !slices.Equal(e.dc.started, []string{"forum1 ✏️ New: Card r5"}) {
		t.Errorf("started %v", e.dc.started)
	}

	// Posts open above the limit stay open, and nothing new starts.
	e.st.posts["g1"]["x1"] = store.Post{RulingID: "x1", ThreadID: "t90", Open: true, Format: 2}
	e.st.posts["g1"]["x2"] = store.Post{RulingID: "x2", ThreadID: "t91", Open: true, Format: 2}
	e.codex.items = append(slices.Clone(list[1:]), item("x1"), item("x2"))
	e.p.posts = nil
	e.dc.reset()
	e.once(t)

	if len(e.dc.started) != 0 {
		t.Errorf("started above the limit: %v", e.dc.started)
	}
}

func TestMigrateOpenPost(t *testing.T) {
	e := newEnv(t)
	it := item("r1")
	it.Change = "edit"
	it.AnswerDiff = []DiffPart{{"=", "Text "}, {"-", "r1"}, {"+", "r1b"}}
	e.codex.items = []Item{it}

	// An open post of the old layout: its digest has no valid parts.
	e.st.posts["g1"] = map[string]store.Post{"r1": {
		RulingID: "r1", ThreadID: "t1", Open: true, Revision: 1, Digest: "a:b:c:d", Pinned: true,
	}}
	e.dc.n = 1
	e.once(t)

	post := e.st.posts["g1"]["r1"]
	if !slices.Equal(e.dc.edits, []string{"t1 name=✏️ Edit: Card r1 tags=[tag-Edit]"}) ||
		len(e.dc.bodies) != 1 || len(e.dc.reacts) != 3 ||
		e.dc.reacts[0] != "t1 ✅" || post.Format != FormatVersion || post.DiffID == "" ||
		len(e.dc.sent) != 1 || len(e.dc.sentFull) != 1 {
		t.Fatalf("edits %v bodies %v reacts %v sent %v post %+v",
			e.dc.edits, e.dc.bodies, e.dc.reacts, e.dc.sent, post)
	}

	// The migration converts the message to V2: the text, then the button.
	if comps := innerComponents(*e.dc.edited[0].Components); len(comps) != 2 ||
		layoutOf(digestOf(post)[partBody]) != layoutV2 {
		t.Errorf("button missing: %v", comps)
	}

	// Done: no more calls.
	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls after the migration: %d", e.dc.calls)
	}
}

func TestMigrateClosedPosts(t *testing.T) {
	e := newEnv(t)

	// Five closed posts of the old layout, one closed post of the new one.
	e.st.posts["g1"] = map[string]store.Post{}

	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("r%d", i)
		e.st.posts["g1"][id] = store.Post{
			RulingID: id,
			ThreadID: fmt.Sprintf("t%d", i),
			Digest:   "a:b:c",
		}
		e.codex.ended[id] = ended(item(id), "published")
	}

	e.st.posts["g1"]["done"] = store.Post{
		RulingID: "done", ThreadID: "t9", Format: FormatVersion, Digest: "t:b:c:d:f",
	}
	e.dc.n = 9

	// The first run knows no enabled server, so it asks for no legacy post.
	e.once(t)

	if len(e.codex.last.Legacy) != 0 {
		t.Fatalf("legacy before a forum was seen: %v", e.codex.last.Legacy)
	}

	e.dc.reset()
	e.once(t)

	if !slices.Equal(e.codex.last.Legacy, []string{"r1", "r2", "r3", "r4", "r5"}) {
		t.Fatalf("legacy %v", e.codex.last.Legacy)
	}

	// Three posts at most: unarchive and rename together, edit, archive again.
	wantEdits := []string{}

	for _, id := range []string{"t1", "t2", "t3"} {
		wantEdits = append(wantEdits,
			id+" name=✅ Published: Card r"+id[1:]+
				" archived=false locked=false tags=[tag-New tag-Published]",
			id+" archived=true")
	}

	if !slices.Equal(e.dc.edits, wantEdits) || len(e.dc.bodies) != 3 || len(e.dc.reacts) != 9 ||
		len(e.dc.joins) != 0 || len(e.dc.pins) != 0 || len(e.dc.sent) != 0 {
		t.Fatalf("edits %v\nbodies %v reacts %d sent %v", e.dc.edits, e.dc.bodies, len(e.dc.reacts),
			e.dc.sent)
	}

	for _, ed := range e.dc.edits {
		if strings.Contains(ed, "locked=true") {
			t.Errorf("locked: %s", ed)
		}
	}

	for _, id := range []string{"r1", "r2", "r3"} {
		if p := e.st.posts["g1"][id]; p.Format != FormatVersion || p.Open {
			t.Errorf("%s: %+v", id, p)
		}
	}

	if e.st.posts["g1"]["r4"].Format != 0 {
		t.Errorf("r4 was rewritten: %+v", e.st.posts["g1"]["r4"])
	}

	// The next run takes the rest.
	e.dc.reset()
	e.once(t)

	if len(e.dc.bodies) != 2 || e.st.posts["g1"]["r5"].Format != FormatVersion {
		t.Errorf("second batch: bodies %v", e.dc.bodies)
	}

	e.once(t)

	if len(e.codex.last.Legacy) != 0 {
		t.Errorf("legacy after the migration: %v", e.codex.last.Legacy)
	}
}

func TestMigrateCap(t *testing.T) {
	// Open posts go first, and at most three posts of the old layout in a run.
	e := newEnv(t)
	e.st.posts["g1"] = map[string]store.Post{}

	var list []Item

	for i := 1; i <= 4; i++ {
		id := fmt.Sprintf("r%d", i)
		list = append(list, item(id))
		e.st.posts["g1"][id] = store.Post{
			RulingID: id, ThreadID: fmt.Sprintf("t%d", i), Open: true, Pinned: true, Revision: 1,
		}
	}

	e.st.posts["g1"]["c1"] = store.Post{RulingID: "c1", ThreadID: "t9"}
	e.codex.ended["c1"] = ended(item("c1"), "published")
	e.codex.items = list
	e.dc.n = 9

	e.once(t)

	migrated := 0

	for _, p := range e.st.posts["g1"] {
		if p.Format == FormatVersion {
			migrated++
		}
	}

	if migrated != MigrateBatch || e.st.posts["g1"]["c1"].Format != 0 {
		t.Errorf("migrated %d, closed %+v", migrated, e.st.posts["g1"]["c1"])
	}
}

func TestRenameLimit(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	rename := func(approvals int) {
		it := item("r1")
		it.Approvals = approvals
		e.codex.items = []Item{it}
		e.dc.reset()
		e.once(t)
	}

	// The step changes the title twice, then a third rename waits.
	it := item("r1")
	it.Step = stepChanges
	e.codex.items = []Item{it}
	e.dc.reset()
	e.once(t) // rename 1

	rename(1) // rename 2

	if len(e.dc.edits) != 1 {
		t.Fatalf("second rename: %v", e.dc.edits)
	}

	rename(0) // the third would exceed 2 in 10 minutes

	post := e.st.posts["g1"]["r1"]
	for _, ed := range e.dc.edits {
		if strings.Contains(ed, "name=") {
			t.Errorf("a third rename in ten minutes: %v", e.dc.edits)
		}
	}

	// The tags change at once, the title waits.
	if len(e.dc.edits) != 1 || !strings.Contains(e.dc.edits[0], "tags=[tag-New]") {
		t.Errorf("edits %v", e.dc.edits)
	}

	// The digest still differs, so a later run renames.
	e.now = e.now.Add(renameWindow)
	e.dc.reset()
	e.once(t)

	if len(e.dc.edits) != 1 || !strings.Contains(e.dc.edits[0], "name=✏️ New: Card r1") {
		t.Errorf("after the window: %v (post %+v)", e.dc.edits, post)
	}
}

func TestRateLimited(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1", "r2")
	e.once(t)

	// Discord limits the rename of t1 for 30 minutes.
	e.dc.editErr["t1"] = &discordgo.RateLimitError{RateLimit: &discordgo.RateLimit{
		TooManyRequests: &discordgo.TooManyRequests{RetryAfter: 30 * time.Minute},
		URL:             "https://discord.com/api/channels/t1",
	}}

	a, b := item("r1"), item("r2")
	a.Approvals, b.Approvals = 1, 1
	e.codex.items = []Item{a, b}
	e.dc.reset()

	begin := time.Now()
	e.once(t)

	if time.Since(begin) > 5*time.Second {
		t.Fatal("the poster slept")
	}

	// t2 went on, t1 got no other call.
	if len(e.dc.edits) != 1 || !strings.HasPrefix(e.dc.edits[0], "t2 ") || len(e.dc.bodies) != 1 ||
		!strings.HasPrefix(e.dc.bodies[0], "t2/") {
		t.Fatalf("edits %v bodies %v", e.dc.edits, e.dc.bodies)
	}

	// Before the pause ends nothing touches t1.
	e.now = e.now.Add(10 * time.Minute)
	e.dc.reset()
	e.once(t)

	if e.dc.calls != 0 {
		t.Errorf("calls during the pause: %v %v", e.dc.edits, e.dc.bodies)
	}

	// After it, the next run retries.
	delete(e.dc.editErr, "t1")

	e.now = e.now.Add(21 * time.Minute)
	e.dc.reset()
	e.once(t)

	if len(e.dc.edits) != 1 || !strings.HasPrefix(e.dc.edits[0], "t1 name=☑️ New: Card r1") {
		t.Errorf("retry: %v", e.dc.edits)
	}
}

func TestForumTags(t *testing.T) {
	e := newEnv(t)
	e.dc.tags = map[string][]discordgo.ForumTag{"forum1": {{ID: "keep", Name: "Edit"}}}
	e.codex.items = items("r1")
	e.once(t)

	// The missing tags were added, the existing one stayed.
	if len(e.dc.tags["forum1"]) != len(TagNames) || e.dc.tags["forum1"][0].ID != "keep" ||
		!slices.Equal(e.dc.startTags[0], []string{"tag-New"}) {
		t.Errorf("tags %v applied %v", e.dc.tags["forum1"], e.dc.startTags)
	}

	// The tag change needs a permission. The bot posts without tags, and tries
	// again in an hour.
	e = newEnv(t)
	e.dc.tags = nil
	e.dc.tagErr = fmt.Errorf("HTTP 403 Forbidden, Missing Permissions")

	var logs strings.Builder

	e.p.Log = slog.New(slog.NewTextHandler(&logs, nil))
	e.codex.items = items("r1", "r2")
	e.once(t)

	if len(e.dc.started) != 2 || len(e.dc.startTags[0]) != 0 {
		t.Fatalf("started %v tags %v", e.dc.started, e.dc.startTags)
	}

	if strings.Count(logs.String(), "add the tags") != 1 {
		t.Errorf("log %q", logs.String())
	}

	e.dc.reset()
	e.now = e.now.Add(30 * time.Minute)
	e.once(t)

	if e.dc.calls != 0 || strings.Count(logs.String(), "add the tags") != 1 {
		t.Errorf("a retry within the hour: calls %d", e.dc.calls)
	}

	// The permission came: the next hourly try adds the tags, and the posts
	// get them.
	e.dc.tagErr = nil
	e.now = e.now.Add(time.Hour)
	e.dc.reset()
	e.once(t)

	if len(e.dc.tags["forum1"]) != len(TagNames) ||
		!slices.Equal(e.dc.edits, []string{
			"t1 tags=[tag-New]", "t2 tags=[tag-New]",
		}) {
		t.Errorf("tags %v edits %v", e.dc.tags["forum1"], e.dc.edits)
	}
}

func TestTitleAndBody(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Item)
		want string
	}{
		{"new", func(*Item) {}, "✏️ New: Card r1"},
		{"merge", func(i *Item) { i.Change = "merge" }, "🔀 Merge: Card r1"},
		{"one approval", func(i *Item) { i.Approvals = 1 }, "☑️ New: Card r1"},
		{"delete", func(i *Item) { i.Change = "delete"; i.Approvals = 2 }, "☑️ Delete: Card r1"},
		{"withdraw", func(i *Item) { i.Change = "withdraw" }, "✏️ Withdraw: Card r1"},
		{"edit", func(i *Item) { i.Change = "edit" }, "✏️ Edit: Card r1"},
		{"changes", func(i *Item) { i.Step = stepChanges; i.Approvals = 1 }, "↩️ New: Card r1"},
		{"published", func(i *Item) { i.Outcome = "published" }, "✅ Published: Card r1"},
		{"merged", func(i *Item) { i.Outcome = "merged" }, "✅ Merged: Card r1"},
		{"cancelled", func(i *Item) { i.Outcome = "cancelled" }, "🗑️ Cancelled: Card r1"},
	}

	for _, c := range cases {
		it := item("r1")
		c.mod(&it)

		if got := Title(it); got != c.want {
			t.Errorf("%s: title %q, want %q", c.name, got, c.want)
		}
	}

	long := item("r1")
	long.Title = strings.Repeat("Æmber ", 40)

	if tt := Title(long); len([]rune(tt)) != maxTitle || !strings.HasSuffix(tt, "…") ||
		!strings.HasPrefix(tt, "✏️ New: ") {
		t.Errorf("long title %q", tt)
	}

	// The tags of a post.
	tags := map[string]Item{}
	edit := item("r1")
	edit.Change, edit.Approvals = "edit", 1
	tags["Edit,1 approval"] = edit

	changes := item("r1")
	changes.Step = stepChanges
	tags["New,Changes asked"] = changes

	done := item("r1")
	done.Change, done.Outcome = "merge", "merged"
	tags["Merge,Published"] = done

	gone := item("r1")
	gone.Change, gone.Outcome = "new", "cancelled"
	tags["New,Cancelled"] = gone
	tags["New"] = item("r1")

	for want, it := range tags {
		if got := strings.Join(Tags(it), ","); got != want {
			t.Errorf("tags %q, want %q", got, want)
		}
	}

	// The status line.
	status := map[string]func(*Item){
		"Status: ○○ **0 of 2 approvals**":                  func(*Item) {},
		"Status: ●○ **1 of 2 approvals** · 2 revisions":    func(i *Item) { i.Approvals, i.Revisions = 1, 2 },
		"Status: ●● **Waits for an editor to publish it**": func(i *Item) { i.Approvals, i.Step = 2, stepEditor },
		"Status: ○ **0 of 1 approval** · approved by A, B": func(i *Item) { i.Needed, i.Approvers = 1, []string{"A", "B"} },
		"Status: ●○ **↩️ Changes asked** · 3 revisions":    func(i *Item) { i.Approvals, i.Step, i.Revisions = 1, stepChanges, 3 },
		"Status: **0 approvals**":                          func(i *Item) { i.Needed = 0 },
	}

	for want, mod := range status {
		it := item("r1")
		mod(&it)

		if got, _, _ := strings.Cut(Body(it), "\n"); got != want {
			t.Errorf("status %q, want %q", got, want)
		}
	}

	// A merge links the original. Empty parts are left out.
	m := item("r1")
	m.Change, m.OriginalURL = "merge", "https://x/original"

	if got := Body(m); got != "Status: ○○ **0 of 2 approvals**\n**Draft** · New Commentary\n\n"+
		"**Card r1**\nOriginal: <https://x/original>\nText r1" {
		t.Errorf("merge body %q", got)
	}

	// A long text is cut, never the status line or the source.
	big := item("r1")
	big.Answer = strings.Repeat("é", 3000)
	big.Source, big.SourceURL = "Source", "https://x/s"
	big.Note, big.NoteAuthor = strings.Repeat("n", 900), "Ann"
	big.Asks = []Ask{{"A", strings.Repeat("a", 900)}, {"B", "b"}, {"C", "c"}, {"D", "d"}}

	b := Body(big)
	if len(b) > maxMessage || !strings.HasPrefix(b, "Status: ○○ **0 of 2 approvals**\n") ||
		!strings.HasSuffix(b, "**Source:** _[Source](https://x/s)_") || !strings.Contains(b, "…") ||
		strings.Contains(b, "D asked") {
		t.Errorf("big body: %d bytes\n%s", len(b), b)
	}

	if r := Revised(Item{Revision: 2}, "https://x/t"); r != "[Revision 2 is up.](<https://x/t>)" {
		t.Errorf("revised %q", r)
	}

	if d := DiffBody(Item{AnswerDiff: []DiffPart{{"=", "A "}, {"-", "*a* "}, {"+", "b."}}}); d !=
		"**Changes from the published text**\nA ~~\\*a\\*~~ __b.__" {
		t.Errorf("diff %q", d)
	}

	if DiffBody(Item{}) != "" {
		t.Error("a diff for no change")
	}
}

// TestSyncNotModified checks that the poster sends the ETag of the last
// answer and keeps that answer when Codex answers 304.
func TestSyncNotModified(t *testing.T) {
	var tags []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tags = append(tags, r.Header.Get("If-None-Match"))
		if r.Header.Get("If-None-Match") == `"a1"` {
			w.WriteHeader(http.StatusNotModified)

			return
		}

		w.Header().Set("ETag", `"a1"`)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"servers": []string{"g1"}, "items": []Item{{ID: "r1"}},
		})
	}))
	t.Cleanup(srv.Close)

	p := &Poster{URL: srv.URL, Secret: "s", HTTP: srv.Client()}

	for range 2 {
		on, ans, err := p.sync(t.Context(), request{})
		if err != nil {
			t.Fatal(err)
		}

		if !slices.Equal(on, []string{"g1"}) || len(ans.Items) != 1 || ans.Items[0].ID != "r1" {
			t.Errorf("sync = %v, %+v", on, ans)
		}
	}

	if !slices.Equal(tags, []string{"", `"a1"`}) {
		t.Errorf("If-None-Match = %q, want none and then the ETag", tags)
	}
}

// TestPostsAreKept checks that the poster reads the posts of a server from
// the store only at the start and after a new Codex answer, and that a save
// reaches the kept posts.
func TestPostsAreKept(t *testing.T) {
	fs := &fakeStore{posts: map[string]map[string]store.Post{
		"g1": {"r1": {RulingID: "r1", ThreadID: "t1", Open: true}},
	}}
	p := &Poster{Store: fs}

	for range 3 {
		posts, err := p.postsOf(t.Context(), "g1")
		if err != nil {
			t.Fatal(err)
		}

		if len(posts) != 1 || !posts["r1"].Open {
			t.Fatalf("posts = %+v", posts)
		}

		// A copy for the caller: a change to it does not reach the kept posts.
		delete(posts, "r1")
	}

	if fs.reads != 1 {
		t.Errorf("store reads = %d, want 1", fs.reads)
	}

	if err := p.savePost(
		t.Context(),
		"g1",
		store.Post{RulingID: "r2", ThreadID: "t2"},
	); err != nil {
		t.Fatal(err)
	}

	posts, err := p.postsOf(t.Context(), "g1")
	if err != nil {
		t.Fatal(err)
	}

	if len(posts) != 2 || posts["r2"].ThreadID != "t2" || fs.reads != 1 ||
		len(fs.posts["g1"]) != 2 {
		t.Errorf("after a save: posts = %+v, store reads = %d", posts, fs.reads)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"a1"`)
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": []string{"g1"}})
	}))
	t.Cleanup(srv.Close)

	p.URL, p.Secret, p.HTTP = srv.URL, "s", srv.Client()

	if _, _, err := p.sync(t.Context(), request{}); err != nil {
		t.Fatal(err)
	}

	if _, err := p.postsOf(t.Context(), "g1"); err != nil {
		t.Fatal(err)
	}

	if fs.reads != 2 {
		t.Errorf("store reads after a new answer = %d, want 2", fs.reads)
	}
}

func TestPinRetry(t *testing.T) {
	e := newEnv(t)
	e.dc.noPin = true
	e.codex.items = items("r1")
	e.once(t)

	if e.st.posts["g1"]["r1"].Pinned {
		t.Fatal("pinned without permission")
	}

	// The next pin waits for pinRetry.
	e.dc.noPin = false
	e.dc.reset()
	e.once(t)

	if len(e.dc.pins) != 0 {
		t.Fatalf("pin before the wait: %v", e.dc.pins)
	}

	e.now = e.now.Add(pinRetry)
	e.once(t)

	if !e.st.posts["g1"]["r1"].Pinned || !slices.Equal(e.dc.pins, []string{"t1/t1"}) {
		t.Errorf("pin again: %+v %v", e.st.posts["g1"]["r1"], e.dc.pins)
	}
}

func TestNoReactionsAreAdded(t *testing.T) {
	e := newEnv(t)
	e.codex.items = items("r1")
	e.once(t)

	if len(e.dc.reacts) != 0 {
		t.Errorf("reactions: %v", e.dc.reacts)
	}
}

// editText is the text of an edit of the first message: the content of a
// classic message, the text display of a V2 message.
func editText(m *discordgo.MessageEdit) string {
	if m.Content != nil && *m.Content != "" {
		return *m.Content
	}

	if m.Components != nil {
		for _, c := range innerComponents(*m.Components) {
			if t, ok := c.(discordgo.TextDisplay); ok {
				return t.Content
			}
		}
	}

	return ""
}

// innerComponents is the components of the container of a V2 message, or the
// components themselves of a classic one.
func innerComponents(comps []discordgo.MessageComponent) []discordgo.MessageComponent {
	if len(comps) == 1 {
		if c, ok := comps[0].(discordgo.Container); ok {
			return c.Components
		}
	}

	return comps
}
