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
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

type fakeStore struct {
	posts map[string]map[string]store.Post
}

func (f *fakeStore) Posts(_ context.Context, g string) (map[string]store.Post, error) {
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

type fakeDiscord struct {
	guilds  []string
	forums  map[string]string
	n       int
	started []string
	sent    []string
	edits   []string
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
	f.edits = append(f.edits, fmt.Sprintf("%s archived=%v", ch, *e.Archived))

	return &discordgo.Channel{}, nil
}

func items(ids ...string) []Item {
	out := make([]Item, 0, len(ids))
	for _, id := range ids {
		out = append(
			out,
			Item{
				ID:     id,
				Kind:   "commentary",
				Step:   "judge",
				Needed: 2,
				Answer: "Text " + id,
				Cards: []string{
					"Card " + id,
				},
				URL: "https://learn.keyforge.cards/rulings/review/" + id,
			},
		)
	}

	return out
}

// learnAPI answers like the learn bot API. Each server in on is on. It
// records the server names of the last report.
func learnAPI(t *testing.T, list *[]Item, on []string, reported *[]string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer s" {
			http.Error(w, "no", http.StatusUnauthorized)

			return
		}

		var in struct {
			Servers []struct{ ID, Name string }
		}

		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)

			return
		}

		*reported = (*reported)[:0]
		for _, s := range in.Servers {
			*reported = append(*reported, s.ID+"="+s.Name)
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"servers": on, "items": *list})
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
	api := learnAPI(t, &list, []string{"g1", "g2"}, &reported)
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

	if got := Body(it); got != "Waits for an editor to publish it.\n\n**Q:** Q?\n**A:** A.\n\n"+
		"Give your verdict on the review page: <https://x/1>" {
		t.Errorf("body %q", got)
	}

	it.Step, it.Needed, it.Approvals = "judge", 2, 1
	it.Why = "New ruling proposal."
	it.OriginTitle, it.OriginURL = "Bad Penny Press: Issue #9", "https://x/9"

	if got := Body(it); got != "Waits for judge approval 2 of 2.\nNew ruling proposal.\n"+
		"Source: Bad Penny Press: Issue #9 <https://x/9>\n\n**Q:** Q?\n**A:** A.\n\n"+
		"Give your verdict on the review page: <https://x/1>" {
		t.Errorf("body with a source %q", got)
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
		!strings.HasSuffix(b, "<https://x/2>") {
		t.Errorf("long body: %d bytes", len(b))
	}

	if tt := Title(
		long,
	); len(tt) > maxTitle || !utf8.ValidString(tt) ||
		!strings.HasSuffix(tt, "…") {
		t.Errorf("long title %q", tt)
	}
}
