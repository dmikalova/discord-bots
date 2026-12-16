package gateway

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/card"
	"github.com/dmikalova/keyforge-data/rulingsfeed"

	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/decks"
	"github.com/dmikalova/discord-bots/internal/store"
)

type fakeCards struct{ s *cards.Snapshot }

func (f fakeCards) Current() *cards.Snapshot                        { return f.s }
func (fakeCards) Languages() []string                               { return []string{"en"} }
func (fakeCards) Localized(context.Context, string) *card.Localized { return nil }

type fakeDecks struct{}

func (fakeDecks) Search(_ context.Context, q string, _ int) (*decks.Result, error) {
	if q != decks.NameQuery("Otto") {
		return &decks.Result{}, nil
	}

	return &decks.Result{Total: 2, Decks: []decks.Deck{
		{Name: "Otto the Bold", Houses: []string{"dis"}},
		{Name: "“Otto”", Houses: []string{"mars"}},
	}}, nil
}

func (fakeDecks) Fields(context.Context) ([]decks.Field, error) { return nil, nil }

type fakeSettings struct{ s store.Settings }

func (f fakeSettings) Get(context.Context, string) (store.Settings, error) { return f.s, nil }
func (fakeSettings) Put(context.Context, string, store.Settings) error     { return nil }

type fakeSender struct {
	mu      sync.Mutex
	sent    []*discordgo.MessageSend
	edited  []*discordgo.MessageEdit
	deleted []string
}

func (f *fakeSender) ChannelMessageSendComplex(
	_ string,
	data *discordgo.MessageSend,
	_ ...discordgo.RequestOption,
) (*discordgo.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.sent = append(f.sent, data)

	return &discordgo.Message{ID: "r" + strconv.Itoa(len(f.sent))}, nil
}

func (f *fakeSender) ChannelMessageEditComplex(
	m *discordgo.MessageEdit,
	_ ...discordgo.RequestOption,
) (*discordgo.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.edited = append(f.edited, m)

	return &discordgo.Message{ID: m.ID}, nil
}

func (f *fakeSender) ChannelMessageDelete(_, id string, _ ...discordgo.RequestOption) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.deleted = append(f.deleted, id)

	return nil
}

func (f *fakeSender) deletedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.deleted)
}

func bot(brackets bool) *Bot {
	snap := cards.NewSnapshot(&card.Dataset{Cards: []card.Card{
		{ID: "anger-brobnar", Title: "Anger", Folded: "anger"},
		{ID: "plague-wind-dis", Title: "Plague Wind", Folded: "plague wind"},
	}})

	return &Bot{
		Cards:    fakeCards{snap},
		Decks:    fakeDecks{},
		Settings: fakeSettings{store.Settings{Brackets: brackets, Language: "en"}},
		MissLife: 20 * time.Millisecond,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func message(content string, isBot bool) *discordgo.Message {
	return &discordgo.Message{
		ID: "m", ChannelID: "c", GuildID: "g", Content: content,
		Author: &discordgo.User{ID: "u", Bot: isBot},
	}
}

func TestAnswer(t *testing.T) {
	cases := []struct {
		name     string
		brackets bool
		msg      *discordgo.Message
		want     int
	}{
		{"card", true, message("play [Anger]", false), 1},
		{"unknown card", true, message("play [Zzzz]", false), 0},
		{"deck", true, message("my d[Otto]", false), 1},
		{"unknown deck", true, message("my d[Zzzz]", false), 1},
		{"brackets off deck", false, message("my d[Otto]", false), 0},
		{"brackets off", false, message("play [Anger]", false), 0},
		{"from a bot", true, message("play [Anger]", true), 0},
		{
			"direct message",
			true,
			&discordgo.Message{Content: "[Anger]", Author: &discordgo.User{}},
			0,
		},
	}

	for _, tc := range cases {
		s := &fakeSender{}
		if err := bot(tc.brackets).Answer(context.Background(), s, tc.msg); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}

		if len(s.sent) != tc.want {
			t.Errorf("%s: sent %d messages, want %d", tc.name, len(s.sent), tc.want)
		}
	}
}

func TestAnswerCardsAndDeck(t *testing.T) {
	s := &fakeSender{}
	if err := bot(
		true,
	).Answer(context.Background(), s, message("[Anger] with d[Otto]", false)); err != nil {
		t.Fatal(err)
	}

	if len(s.sent) != 1 || len(s.sent[0].Embeds) != 2 {
		t.Fatalf("sent = %+v", s.sent)
	}

	if got := s.sent[0].Embeds[1]; got.Title != "“Otto”" || got.Description != "mars" {
		t.Fatalf("deck embed = %+v", got)
	}
}

// TestAnswerManyCards checks that two or more cards get one embed with
// the names as links and one gallery image.
func TestAnswerManyCards(t *testing.T) {
	s := &fakeSender{}
	msg := message("[Anger] then [plague wind] and [anger] again", false)

	if err := bot(true).Answer(context.Background(), s, msg); err != nil {
		t.Fatal(err)
	}

	if len(s.sent) != 1 || len(s.sent[0].Embeds) != 1 {
		t.Fatalf("sent = %+v", s.sent)
	}

	e := s.sent[0].Embeds[0]
	if e.Title != "2 cards" || !strings.Contains(e.Description, "[Anger](") ||
		!strings.Contains(e.Description, "[Plague Wind](") || e.Image == nil ||
		!strings.Contains(e.Image.URL, "/grid.jpg?q=") ||
		!strings.Contains(e.Image.URL, "plague+wind") &&
			!strings.Contains(e.Image.URL, "Plague+Wind") {
		t.Fatalf("embed = %+v, image %+v", e, e.Image)
	}
}

// TestAnswerRulingsMenu checks that a card with rulings gets the menu.
func TestAnswerRulingsMenu(t *testing.T) {
	b := bot(true)
	b.Rulings = fakeFeed{rulingsfeed.NewIndex(&rulingsfeed.File{Rulings: []rulingsfeed.Ruling{
		{ID: "r1", Kind: rulingsfeed.KindFAQ, Answer: "Yes.", Cards: []string{"anger-brobnar"}},
	}})}

	s := &fakeSender{}
	if err := b.Answer(context.Background(), s, message("play [Anger]", false)); err != nil {
		t.Fatal(err)
	}

	if len(s.sent) != 1 || len(s.sent[0].Components) != 1 {
		t.Fatalf("sent = %+v", s.sent)
	}
}

type fakeFeed struct{ ix *rulingsfeed.Index }

func (f fakeFeed) Current() *rulingsfeed.Index { return f.ix }

func TestDeckMiss(t *testing.T) {
	s := &fakeSender{}
	if err := bot(true).Answer(context.Background(), s, message("my d[Zzzz]", false)); err != nil {
		t.Fatal(err)
	}

	if len(s.sent) != 1 || len(s.sent[0].Embeds) != 0 ||
		!strings.Contains(s.sent[0].Content, "No deck matches d[Zzzz]") {
		t.Fatalf("sent = %+v", s.sent)
	}

	deadline := time.Now().Add(time.Second)
	for len(s.deletedIDs()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	if got := s.deletedIDs(); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("deleted = %q, want the miss reply", got)
	}
}

func TestUpdate(t *testing.T) {
	b := bot(true)
	b.MissLife = time.Hour
	s := &fakeSender{}
	ctx := context.Background()

	if err := b.Answer(ctx, s, message("no brackets yet", false)); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		content              string
		sent, edited, delete int
	}{
		{"no brackets yet", 0, 0, 0},
		{"now [Anger]", 1, 0, 0},
		{"now [Anger] and d[Otto]", 1, 1, 0},
		{"no cards now", 1, 1, 1},
	}

	for _, st := range steps {
		m := message(st.content, false)
		if err := b.Update(ctx, s, m); err != nil {
			t.Fatal(err)
		}

		if len(s.sent) != st.sent || len(s.edited) != st.edited || len(s.deleted) != st.delete {
			t.Fatalf("%q: sent %d, edited %d, deleted %d", st.content,
				len(s.sent), len(s.edited), len(s.deleted))
		}
	}

	if got := *s.edited[0].Embeds; len(got) != 2 || got[1].Description != "mars" {
		t.Fatalf("edit = %+v", got)
	}
}

func TestUpdateUnseenAndDelete(t *testing.T) {
	b := bot(true)
	s := &fakeSender{}
	ctx := context.Background()

	if err := b.Update(ctx, s, message("[Anger]", false)); err != nil || len(s.sent) != 0 {
		t.Fatalf("an unseen message got a reply: %v", err)
	}

	if err := b.Answer(ctx, s, message("[Anger]", false)); err != nil {
		t.Fatal(err)
	}

	if err := b.Delete(s, "c", "m"); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(s.deleted, []string{"r1"}) {
		t.Fatalf("deleted = %q", s.deleted)
	}
}
