package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/decks"
	"github.com/dmikalova/discord-bots/internal/interactions"
)

// Intents are the Gateway events the bot asks for. Message content is a
// privileged intent: turn it on in the Developer Portal, and apply for it
// before the bot is in 100 servers.
const Intents = discordgo.IntentsGuilds |
	discordgo.IntentsGuildMessages |
	discordgo.IntentsMessageContent

// deckTimeout bounds the deck searches of one message.
const deckTimeout = 5 * time.Second

// Bot answers [card name] and d[deck name] in messages.
type Bot struct {
	Cards    interactions.Cards
	Decks    interactions.Decks
	Settings interactions.Settings
	Log      *slog.Logger
}

// Run connects to the Gateway and answers messages until ctx ends.
// discordgo reconnects and resumes the session by itself.
func (b *Bot) Run(ctx context.Context, token string) error {
	s, err := discordgo.New("Bot " + token)
	if err != nil {
		return fmt.Errorf("make the Discord session: %w", err)
	}

	s.Identify.Intents = Intents
	s.AddHandler(func(s *discordgo.Session, m *discordgo.MessageCreate) {
		b.onMessage(ctx, s, m)
	})
	s.AddHandler(func(_ *discordgo.Session, r *discordgo.Ready) {
		b.Log.Info("gateway ready", "servers", len(r.Guilds))
	})

	if err := s.Open(); err != nil {
		return fmt.Errorf("open the Gateway: %w", err)
	}

	<-ctx.Done()

	return s.Close()
}

// Sender is the part of a discordgo session that a reply uses.
type Sender interface {
	ChannelMessageSendComplex(
		channelID string,
		data *discordgo.MessageSend,
		options ...discordgo.RequestOption,
	) (*discordgo.Message, error)
}

func (b *Bot) onMessage(ctx context.Context, s *discordgo.Session, m *discordgo.MessageCreate) {
	if err := b.Answer(ctx, s, m.Message); err != nil {
		b.Log.Warn("answer a message", "error", err)
	}
}

// Answer replies to a message with the cards and decks that it names in
// brackets. It ignores bots, direct messages and servers that turned
// brackets off.
func (b *Bot) Answer(ctx context.Context, s Sender, m *discordgo.Message) error {
	if m.Author == nil || m.Author.Bot || m.GuildID == "" {
		return nil
	}

	lookups := Parse(m.Content)
	if len(lookups.Cards) == 0 && len(lookups.Decks) == 0 {
		return nil
	}

	settings, err := b.Settings.Get(ctx, m.GuildID)
	if err != nil {
		b.Log.Warn("read the server settings", "error", err)
	}

	if !settings.Brackets {
		return nil
	}

	snap := b.Cards.Current()
	loc := b.Cards.Localized(ctx, settings.Language)

	var embeds []*discordgo.MessageEmbed

	for _, name := range lookups.Cards {
		if c, ok := snap.Match(name); ok {
			embeds = append(embeds, cards.Embed(snap, c, loc))
		}
	}

	embeds = append(embeds, b.deckEmbeds(ctx, snap, lookups.Decks)...)
	embeds = embeds[:min(len(embeds), MaxCards)]

	if len(embeds) == 0 {
		return nil
	}

	_, err = s.ChannelMessageSendComplex(m.ChannelID, &discordgo.MessageSend{
		Embeds:          embeds,
		Reference:       m.Reference(),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	if err != nil {
		return fmt.Errorf("send the cards: %w", err)
	}

	return nil
}

// deckEmbeds finds the first deck of each name. A failed search skips the
// deck: a wrong reply is worse than no reply in a chat.
func (b *Bot) deckEmbeds(
	ctx context.Context,
	snap *cards.Snapshot,
	names []string,
) []*discordgo.MessageEmbed {
	if b.Decks == nil || len(names) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, deckTimeout)
	defer cancel()

	var out []*discordgo.MessageEmbed

	for _, name := range names {
		r, err := b.Decks.Search(ctx, decks.NameQuery(name), 1)
		if err != nil {
			b.Log.Warn("search a deck", "error", err)
			continue
		}

		if len(r.Decks) > 0 {
			out = append(out, decks.Embed(r.Decks[0], snap.HouseName))
		}
	}

	return out
}
