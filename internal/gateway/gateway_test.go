package gateway

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/card"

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

	return &decks.Result{
		Total: 1,
		Decks: []decks.Deck{{Name: "Otto", Houses: []string{"mars"}}},
	}, nil
}

func (fakeDecks) Fields(context.Context) ([]decks.Field, error) { return nil, nil }

type fakeSettings struct{ s store.Settings }

func (f fakeSettings) Get(context.Context, string) (store.Settings, error) { return f.s, nil }
func (fakeSettings) Put(context.Context, string, store.Settings) error     { return nil }

type fakeSender struct{ sent []*discordgo.MessageSend }

func (f *fakeSender) ChannelMessageSendComplex(
	_ string,
	data *discordgo.MessageSend,
	_ ...discordgo.RequestOption,
) (*discordgo.Message, error) {
	f.sent = append(f.sent, data)
	return &discordgo.Message{}, nil
}

func bot(brackets bool) *Bot {
	snap := cards.NewSnapshot(&card.Dataset{Cards: []card.Card{
		{ID: "anger-brobnar", Title: "Anger", Folded: "anger"},
	}})

	return &Bot{
		Cards:    fakeCards{snap},
		Decks:    fakeDecks{},
		Settings: fakeSettings{store.Settings{Brackets: brackets, Language: "en"}},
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
		{"unknown deck", true, message("my d[Zzzz]", false), 0},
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

	if got := s.sent[0].Embeds[1]; got.Title != "Otto" || got.Description != "mars" {
		t.Fatalf("deck embed = %+v", got)
	}
}
