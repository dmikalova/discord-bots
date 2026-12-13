package gateway

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/interactions"
)

// Intents are the Gateway events the bot asks for. Message content is a
// privileged intent: turn it on in the Developer Portal, and apply for it
// before the bot is in 100 servers.
const Intents = discordgo.IntentsGuilds |
	discordgo.IntentsGuildMessages |
	discordgo.IntentsMessageContent

// Bot answers [card name] in messages.
type Bot struct {
	Cards    interactions.Cards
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

// Answer replies to a message with the cards that it names in brackets. It
// ignores bots, direct messages and servers that turned brackets off.
func (b *Bot) Answer(ctx context.Context, s Sender, m *discordgo.Message) error {
	if m.Author == nil || m.Author.Bot || m.GuildID == "" {
		return nil
	}

	names := Names(m.Content)
	if len(names) == 0 {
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

	for _, name := range names {
		if c, ok := snap.Match(name); ok {
			embeds = append(embeds, cards.Embed(snap, c, loc))
		}
	}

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
