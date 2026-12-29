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
	"unicode/utf8"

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

func (f *fakeStore) PostByThread(_ context.Context, th string) (string, store.Post, error) {
	for g, posts := range f.posts {
		for _, p := range posts {
			if p.ThreadID == th {
				return g, p, nil
			}
		}
	}

	return "", store.Post{}, store.ErrNoPost
}

func (f *fakeStore) SavePost(_ context.Context, g string, p store.Post) error {
	if f.posts[g] == nil {
		f.posts[g] = map[string]store.Post{}
	}

	f.posts[g][p.RulingID] = p

	return nil
}

type fakeDiscord struct {
	guilds  []string
	forums  map[string]string
	n       int
	started []string
	sent    []string
	edits   []string
	// bodies records each edit of a first message, pins each pin.
	bodies []string
	pins   []string
	// noPin fails each pin, as a bot without the Pin Messages permission.
	noPin bool
	// reacts records each reaction change as "+thread emoji" or
	// "-thread emoji user".
	reacts []string
	// reactors are the users of each reaction on every first message.
	reactors map[string][]*discordgo.User
	// joins records each follower add as "thread user".
	joins []string
	// archived are the threads that Discord archived.
	archived map[string]bool
	// files records the attachment names of each new or edited first
	// message.
	files []string
}

func (f *fakeDiscord) ThreadMemberAdd(th, user string, _ ...discordgo.RequestOption) error {
	f.joins = append(f.joins, th+" "+user)

	return nil
}

func (f *fakeDiscord) GuildThreadsActive(
	_ string, _ ...discordgo.RequestOption,
) (*discordgo.ThreadsList, error) {
	out := &discordgo.ThreadsList{}

	for i := 1; i <= f.n; i++ {
		if id := fmt.Sprintf("t%d", i); !f.archived[id] {
			out.Threads = append(out.Threads, &discordgo.Channel{ID: id})
		}
	}

	return out, nil
}

func (f *fakeDiscord) recordFiles(ch string, files []*discordgo.File) {
	for _, file := range files {
		f.files = append(f.files, ch+" "+file.Name)
	}
}

func (f *fakeDiscord) MessageReactions(
	_, _, e string, limit int, _, after string, _ ...discordgo.RequestOption,
) ([]*discordgo.User, error) {
	all := f.reactors[e]

	start := 0
	for i, u := range all {
		if u.ID == after {
			start = i + 1
		}
	}

	return all[start:min(len(all), start+limit)], nil
}

func (f *fakeDiscord) MessageReactionAdd(ch, _, e string, _ ...discordgo.RequestOption) error {
	f.reacts = append(f.reacts, "+"+ch+" "+e)

	return nil
}

func (f *fakeDiscord) MessageReactionRemove(
	ch, _, e, user string, _ ...discordgo.RequestOption,
) error {
	f.reacts = append(f.reacts, "-"+ch+" "+e+" "+user)

	return nil
}

func (f *fakeDiscord) ChannelMessageEditComplex(
	m *discordgo.MessageEdit, _ ...discordgo.RequestOption,
) (*discordgo.Message, error) {
	if m.AllowedMentions == nil || len(m.AllowedMentions.Parse) != 0 {
		return nil, fmt.Errorf("an edit may mention people")
	}

	f.bodies = append(f.bodies, m.Channel+"/"+m.ID+" "+strings.SplitN(*m.Content, "\n", 2)[0])
	f.recordFiles(m.Channel, m.Files)

	if m.Attachments == nil || len(*m.Attachments) != len(m.Files) {
		return nil, fmt.Errorf("an edit keeps the old images")
	}

	return &discordgo.Message{}, nil
}

func (f *fakeDiscord) ChannelMessagePin(ch, id string, _ ...discordgo.RequestOption) error {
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
		out = append(
			out,
			&discordgo.Channel{ID: id, Name: "Assessments", Type: discordgo.ChannelTypeGuildForum},
		)
	}

	return out, nil
}

func (f *fakeDiscord) ForumThreadStartComplex(
	ch string, th *discordgo.ThreadStart, m *discordgo.MessageSend, _ ...discordgo.RequestOption,
) (*discordgo.Channel, error) {
	f.n++
	f.started = append(f.started, ch+" "+th.Name)
	f.recordFiles(fmt.Sprintf("t%d", f.n), m.Files)

	if m.AllowedMentions == nil || len(m.AllowedMentions.Parse) != 0 {
		return nil, fmt.Errorf("a post may mention people")
	}

	return &discordgo.Channel{ID: fmt.Sprintf("t%d", f.n)}, nil
}

func (f *fakeDiscord) ChannelMessageSendComplex(
	ch string, m *discordgo.MessageSend, _ ...discordgo.RequestOption,
) (*discordgo.Message, error) {
	f.sent = append(f.sent, ch+" "+strings.SplitN(m.Content, "\n", 2)[0])

	return &discordgo.Message{}, nil
}

func (f *fakeDiscord) ChannelEditComplex(
	ch string, e *discordgo.ChannelEdit, _ ...discordgo.RequestOption,
) (*discordgo.Channel, error) {
	if e.Name != "" {
		f.edits = append(f.edits, ch+" name="+e.Name)
	} else {
		f.edits = append(f.edits, fmt.Sprintf("%s archived=%v", ch, *e.Archived))
	}

	return &discordgo.Channel{}, nil
}

func items(ids ...string) []Item {
	out := make([]Item, 0, len(ids))
	for _, id := range ids {
		out = append(
			out,
			Item{
				ID:       id,
				Kind:     "commentary",
				Step:     "judge",
				Needed:   2,
				Answer:   "Text " + id,
				Revision: 1,
				Cards: []string{
					"Card " + id,
				},
				URL: "https://Codex.keyforge.cards/rulings/review/" + id,
			},
		)
	}

	return out
}

// codexAPI answers like the Codex bot API. Each server in on is on. It
// records the server names of the last report.
// followers are the judges and editors that the fake Codex API sends.
var followers = []string{"u-judge", "u-editor"}

func codexAPI(t *testing.T, list *[]Item, on []string, reported *[]string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer s" {
			http.Error(w, "no", http.StatusUnauthorized)

			return
		}

		var in struct {
			Servers []struct{ ID, Name string }
			Open    []string
		}

		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)

			return
		}

		*reported = (*reported)[:0]
		for _, s := range in.Servers {
			*reported = append(*reported, s.ID+"="+s.Name)
		}

		// Each open ruling that no longer waits is published.
		closed := map[string]string{}

		for _, id := range in.Open {
			if !slices.ContainsFunc(*list, func(it Item) bool { return it.ID == id }) {
				closed[id] = "published"
			}
		}

		_ = json.NewEncoder(w).
			Encode(map[string]any{
				"servers": on, "items": *list, "closed": closed, "followers": followers,
			})
	}))
	t.Cleanup(srv.Close)

	return srv
}

func TestPosterOnce(t *testing.T) {
	var list []Item
	for i := range 12 {
		list = append(list, items(fmt.Sprintf("r%02d", i))...)
	}

	var reported []string

	// g1 is on and has the forum, g2 is on with no forum, g3 is off.
	api := codexAPI(t, &list, []string{"g1", "g2"}, &reported)
	st := &fakeStore{posts: map[string]map[string]store.Post{}}
	dc := &fakeDiscord{
		guilds: []string{"g1", "g2", "g3"},
		forums: map[string]string{"g1": "forum1", "g3": "forum3"},
	}
	p := &Poster{URL: api.URL, Secret: "s", Store: st, Discord: dc,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	ctx := context.Background()

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	// Only the server that is on and has a forum gets posts, at most
	// MaxOpen. The server that is off gets none, though it has a forum.
	if len(dc.started) != MaxOpen || dc.started[0] != "forum1 Commentary: Card r00" ||
		len(dc.pins) != MaxOpen || dc.pins[0] != "t1/t1" ||
		len(st.posts["g2"]) != 0 || len(st.posts["g3"]) != 0 {
		t.Fatalf("started %v, g2 posts %v, g3 posts %v", dc.started, st.posts["g2"], st.posts["g3"])
	}

	if strings.Join(reported, ",") != "g1=Server g1,g2=Server g2,g3=Server g3" {
		t.Errorf("reported %v", reported)
	}

	// r00 stops waiting: its post closes, and r10 gets the free place.
	list = list[1:]
	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if st.posts["g1"]["r00"].Open || len(dc.edits) != 1 || dc.edits[0] != "t1 archived=true" ||
		!slices.Contains(dc.sent, "t1 This ruling has been published.") ||
		dc.started[len(dc.started)-1] != "forum1 Commentary: Card r10" {
		t.Fatalf(
			"after r00 left: posts %v edits %v started %v",
			st.posts["g1"],
			dc.edits,
			dc.started,
		)
	}

	// r00 waits again at the top: the old post opens again, no new post.
	list = append(items("r00"), list...)
	list = list[:10]

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if !st.posts["g1"]["r00"].Open || st.posts["g1"]["r00"].ThreadID != "t1" ||
		len(dc.started) != 11 {
		t.Fatalf("reopen: posts %v started %d", st.posts["g1"], len(dc.started))
	}

	if dc.sent[len(dc.sent)-1] != "t1 This ruling waits for a review again." {
		t.Errorf("sent %v", dc.sent)
	}

	// A new revision of r01 renames its post, edits the first message and
	// notes the revision. A new approval edits only the first message.
	list[1].Label, list[1].Revision = "Edit Commentary", 2
	list[1].AnswerDiff = []DiffPart{{"=", "Text "}, {"-", "r01"}, {"+", "r01b"}}
	dc.edits, dc.sent = nil, nil

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if len(dc.edits) != 1 || dc.edits[0] != "t2 name=Edit Commentary: Card r01" ||
		len(dc.bodies) != 1 || dc.bodies[0] != "t2/t2 Waits for judge approval 1 of 2." ||
		len(
			dc.sent,
		) != 1 || dc.sent[0] != "t2 [Revision 2 is up.](<https://discord.com/channels/g1/t2/t2>)" {
		t.Fatalf("revision: edits %v bodies %v sent %v", dc.edits, dc.bodies, dc.sent)
	}

	list[1].Approvals = 1
	dc.edits, dc.sent, dc.bodies = nil, nil, nil

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if len(dc.edits) != 0 || len(dc.sent) != 0 || len(dc.bodies) != 1 {
		t.Fatalf("approval: edits %v bodies %v sent %v", dc.edits, dc.bodies, dc.sent)
	}

	// A post from before the bot kept the revision gets its pin and its new
	// text, with no revision note.
	old := st.posts["g1"]["r02"]
	old.Revision, old.Digest, old.Pinned = 0, "", false
	st.posts["g1"]["r02"] = old
	dc.edits, dc.sent, dc.bodies, dc.pins = nil, nil, nil, nil

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if len(dc.pins) != 1 || dc.pins[0] != "t3/t3" || len(dc.sent) != 0 || len(dc.edits) != 1 ||
		len(dc.bodies) != 1 {
		t.Fatalf("old post: pins %v sent %v edits %v", dc.pins, dc.sent, dc.edits)
	}

	// A failed pin waits for a later run.
	old = st.posts["g1"]["r03"]
	old.Pinned = false
	st.posts["g1"]["r03"] = old
	dc.noPin, dc.pins, dc.bodies = true, nil, nil

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if st.posts["g1"]["r03"].Pinned || len(dc.bodies) != 0 {
		t.Fatalf("failed pin: post %+v bodies %v", st.posts["g1"]["r03"], dc.bodies)
	}

	// The next pin waits for pinRetry, so a run before it tries no pin.
	dc.noPin = false
	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if st.posts["g1"]["r03"].Pinned || len(dc.pins) != 0 {
		t.Fatalf("pin before the wait: post %+v pins %v", st.posts["g1"]["r03"], dc.pins)
	}

	later := time.Now().Add(pinRetry)
	p.now = func() time.Time { return later }

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if !st.posts["g1"]["r03"].Pinned || len(dc.pins) != 1 || dc.pins[0] != "t4/t4" {
		t.Fatalf("pin again: post %+v pins %v", st.posts["g1"]["r03"], dc.pins)
	}

	// A wrong secret is an error, and nothing changes.
	p.Secret = "x"
	if err := p.Once(ctx); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("wrong secret: %v", err)
	}
}

func TestTitleAndBody(t *testing.T) {
	it := Item{
		Kind:     "ruling",
		Step:     "editor",
		Question: "Q?",
		Answer:   "A.",
		Cards:    []string{"Anger"},
		URL:      "https://x/1",
	}

	if got := Title(it); got != "FFG ruling: Anger" {
		t.Errorf("title %q", got)
	}

	if got := Body(it); got != "Waits for an editor to publish it.\n\n> **Q:** Q?\n> **A:** A.\n\n"+
		"Review page: <https://x/1>\n-# React 🏁 to publish as an editor, ❌ to ask for changes." {
		t.Errorf("body %q", got)
	}

	it.Step, it.Needed, it.Approvals = "judge", 2, 1
	it.Why = "New ruling proposal."
	it.OriginTitle, it.OriginURL = "Bad Penny Press: Issue #9", "https://x/9"

	if got := Body(it); got != "Waits for judge approval 2 of 2.\nNew ruling proposal.\n"+
		"Source: Bad Penny Press: Issue #9 <https://x/9>\n\n> **Q:** Q?\n> **A:** A.\n\n"+
		"Review page: <https://x/1>\n-# React ✅ to approve as a judge, ❌ to ask for changes." {
		t.Errorf("body with a source %q", got)
	}

	edit := Item{
		Label: "Edit FAQ", Step: "judge", Needed: 2, Revision: 3, Question: "Q?", Answer: "A b.",
		Cards: []string{"Anger"}, URL: "https://x/3",
		AnswerDiff: []DiffPart{{"=", "A "}, {"-", "*a* "}, {"+", "b."}},
	}

	if got := Title(edit); got != "Edit FAQ: Anger" {
		t.Errorf("edit title %q", got)
	}

	if got := Body(edit); !strings.Contains(got, "**What changes**\nA ~~\\*a\\*~~ __b.__\n\n"+
		"**New text**\n> **Q:** Q?\n> **A:** A b.") {
		t.Errorf("edit body %q", got)
	}

	if got := Revised(edit, "https://x/t"); got != "[Revision 3 is up.](<https://x/t>)\n\n"+
		"A ~~\\*a\\*~~ __b.__" {
		t.Errorf("revised %q", got)
	}

	long := Item{
		Kind:   "commentary",
		Needed: 2,
		Answer: strings.Repeat("é", 1500),
		URL:    "https://x/2",
		Cards:  []string{strings.Repeat("Æmber ", 30)},
	}

	if b := Body(
		long,
	); len(b) > maxMessage || !utf8.ValidString(b) ||
		!strings.Contains(b, "<https://x/2>") || !strings.HasSuffix(b, "to ask for changes.") {
		t.Errorf("long body: %d bytes", len(b))
	}

	if tt := Title(
		long,
	); len(tt) > maxTitle || !utf8.ValidString(tt) ||
		!strings.HasSuffix(tt, "…") {
		t.Errorf("long title %q", tt)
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
		on, ans, err := p.sync(t.Context(), nil, nil)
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

	if _, _, err := p.sync(t.Context(), nil, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := p.postsOf(t.Context(), "g1"); err != nil {
		t.Fatal(err)
	}

	if fs.reads != 2 {
		t.Errorf("store reads after a new answer = %d, want 2", fs.reads)
	}
}
