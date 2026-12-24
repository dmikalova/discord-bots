package assessments

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

func TestBotReactions(t *testing.T) {
	list := items("r1")
	list[0].Step = "judge"

	var reported []string

	api := codexAPI(t, &list, []string{"g1"}, &reported)
	st := &fakeStore{posts: map[string]map[string]store.Post{}}
	dc := &fakeDiscord{guilds: []string{"g1"}, forums: map[string]string{"g1": "forum1"}}
	p := &Poster{URL: api.URL, Secret: "s", Store: st, Discord: dc,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(dc.reacts, []string{"+t1 ✅", "+t1 ❌"}) ||
		st.posts["g1"]["r1"].Step != "judge" {
		t.Fatalf("new post reactions %v", dc.reacts)
	}

	// The editor step swaps the judge reaction for the editor reaction.
	list[0].Step = "editor"
	dc.reacts = nil

	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(dc.reacts, []string{"-t1 ✅ @me", "+t1 🏁", "+t1 ❌"}) {
		t.Fatalf("editor step reactions %v", dc.reacts)
	}
}

func TestReact(t *testing.T) {
	var got []verdict

	Codex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s" {
			http.Error(w, "no", http.StatusUnauthorized)

			return
		}

		var v verdict
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)

			return
		}

		got = append(got, v)

		if v.DiscordID == "stranger" {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"no_account"}`)

			return
		}

		_, _ = io.WriteString(w, `{"status":"draft"}`)
	}))
	t.Cleanup(Codex.Close)

	st := &fakeStore{posts: map[string]map[string]store.Post{"g1": {
		"r1": {RulingID: "r1", ThreadID: "t1", Open: true, Revision: 2, Step: "editor"},
		"r2": {RulingID: "r2", ThreadID: "t2", Open: false, Revision: 1, Step: "judge"},
	}}}
	dc := &fakeDiscord{}
	p := &Poster{VerdictURL: Codex.URL, Secret: "s", Store: st, Discord: dc,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()

	event := func(user, thread, msg, emoji string, removed bool) {
		p.React(ctx, "bot", &discordgo.MessageReaction{
			UserID: user, ChannelID: thread, MessageID: msg, Emoji: discordgo.Emoji{Name: emoji},
		}, removed)
	}
	react := func(user, thread, msg, emoji string) { event(user, thread, msg, emoji, false) }

	react("bot", "t1", "t1", EmojiEditor)     // the bot itself
	react("judge", "t1", "m9", EmojiJudge)    // not the first message
	react("judge", "t1", "t1", "👍")           // another emoji
	react("judge", "t2", "t2", EmojiJudge)    // a closed post
	react("judge", "t9", "t9", EmojiJudge)    // no post
	react("ed", "t1", "t1", EmojiEditor)      // an editor approval
	react("ed", "t1", "t1", EmojiChanges)     // changes in the editor step
	react("stranger", "t1", "t1", EmojiJudge) // refused
	// The bot removes the refused reaction: its removal event takes back
	// nothing. The next removal of the same reaction is the user's own.
	event("stranger", "t1", "t1", EmojiJudge, true)
	event("ed", "t1", "t1", EmojiEditor, true)        // the editor takes it back
	event("stranger", "t1", "t1", EmojiChanges, true) // refused retract

	want := []verdict{
		{RulingID: "r1", Revision: 2, DiscordID: "ed", Verdict: "approve", Role: "editor"},
		{RulingID: "r1", Revision: 2, DiscordID: "ed", Verdict: "changes", Role: "editor"},
		{RulingID: "r1", Revision: 2, DiscordID: "stranger", Verdict: "approve", Role: "judge"},
		{RulingID: "r1", Revision: 2, DiscordID: "ed", Verdict: "approve", Role: "editor",
			Retract: true},
		{RulingID: "r1", Revision: 2, DiscordID: "stranger", Verdict: "changes", Role: "editor",
			Retract: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("verdicts %+v", got)
	}

	if !slices.Equal(dc.reacts, []string{"-t1 ✅ stranger"}) {
		t.Errorf("reaction changes %v", dc.reacts)
	}
}

func TestPrune(t *testing.T) {
	users := func(ids ...string) []*discordgo.User {
		out := make([]*discordgo.User, 0, len(ids))
		for _, id := range ids {
			out = append(out, &discordgo.User{ID: id})
		}

		return out
	}

	many := make([]string, 0, 150)
	for i := range 150 {
		many = append(many, fmt.Sprintf("m%03d", i))
	}

	cases := []struct {
		name  string
		it    Item
		exact bool
		judge []string
		want  []string
	}{
		{
			name:  "exact keeps the reactions that hold",
			exact: true,
			it: Item{
				Reactions: []Reaction{{DiscordID: "d1", Role: stepJudge, Verdict: "approve"}},
			},
			judge: []string{"d1", "d2"},
			want:  []string{"-t1 ✅ d2", "-t1 🏁 d3", "-t1 ❌ d4"},
		},
		{
			name: "an old post keeps the approvals while it has some",
			it:   Item{Approvals: 1}, judge: []string{"d1", "d2"},
			want: []string{"-t1 🏁 d3", "-t1 ❌ d4"},
		},
		{
			name: "an old post with no approval loses every reaction",
			it:   Item{}, judge: []string{"d1"},
			want: []string{"-t1 ✅ d1", "-t1 🏁 d3", "-t1 ❌ d4"},
		},
	}

	for _, tc := range cases {
		dc := &fakeDiscord{reactors: map[string][]*discordgo.User{
			EmojiJudge:   append([]*discordgo.User{{ID: "bot", Bot: true}}, users(tc.judge...)...),
			EmojiEditor:  users("d3"),
			EmojiChanges: users("d4"),
		}}
		p := &Poster{Discord: dc, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

		p.prune("t1", tc.it, tc.exact)

		if !slices.Equal(dc.reacts, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, dc.reacts, tc.want)
		}

		// The removal events take back nothing.
		for _, r := range dc.reacts {
			parts := strings.Fields(r[1:])
			if !p.takeDropped(parts[0] + " " + parts[1] + " " + parts[2]) {
				t.Errorf("%s: %s is not marked", tc.name, r)
			}
		}
	}

	dc := &fakeDiscord{reactors: map[string][]*discordgo.User{EmojiJudge: users(many...)}}
	p := &Poster{Discord: dc, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	p.prune("t1", Item{}, true)

	if len(dc.reacts) != 150 {
		t.Errorf("a long list: %d removals", len(dc.reacts))
	}
}

func TestCloseNote(t *testing.T) {
	for status, want := range map[string]string{
		"published": "This ruling has been published.",
		"draft":     "A reviewer asked for changes. The post opens again with the next revision.",
		"":          "This ruling no longer waits for a review. The post is closed.",
	} {
		if got := CloseNote(status); got != want {
			t.Errorf("%q: %q", status, got)
		}
	}
}
