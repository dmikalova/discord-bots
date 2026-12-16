package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/card"

	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/decks"
	"github.com/dmikalova/discord-bots/internal/gallery"
	"github.com/dmikalova/discord-bots/internal/interactions"
	"github.com/dmikalova/discord-bots/internal/rulings"
)

// Intents are the Gateway events the bot asks for. Message content is a
// privileged intent: turn it on in the Developer Portal, and apply for it
// before the bot is in 100 servers.
const Intents = discordgo.IntentsGuilds |
	discordgo.IntentsGuildMessages |
	discordgo.IntentsMessageContent |
	discordgo.IntentsGuildMessageReactions

// deckTimeout bounds the deck searches of one message.
const deckTimeout = 5 * time.Second

// Bot answers [card name] and d[deck name] in messages, and keeps the
// answer in step when the message changes.
type Bot struct {
	Cards    interactions.Cards
	Decks    interactions.Decks
	Settings interactions.Settings
	// Rulings are the published rulings for the rulings menu. Nil shows
	// no menu.
	Rulings rulings.Source
	Log     *slog.Logger
	// MissLife is how long a reply with only misses stays. Zero means 30 s.
	MissLife time.Duration
	// Reactions gets each added or removed reaction in a server, with the
	// user ID of the bot. Nil ignores the reactions.
	Reactions func(ctx context.Context, selfID string, r *discordgo.MessageReaction, removed bool)

	once  sync.Once
	track *tracker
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
		if err := b.Answer(ctx, s, m.Message); err != nil {
			b.Log.Warn("answer a message", "error", err)
		}
	})
	s.AddHandler(func(s *discordgo.Session, m *discordgo.MessageUpdate) {
		if err := b.Update(ctx, s, m.Message); err != nil {
			b.Log.Warn("update a reply", "error", err)
		}
	})
	s.AddHandler(func(s *discordgo.Session, m *discordgo.MessageDelete) {
		if err := b.Delete(s, m.ChannelID, m.ID); err != nil {
			b.Log.Warn("delete a reply", "error", err)
		}
	})
	s.AddHandler(func(s *discordgo.Session, r *discordgo.MessageReactionAdd) {
		if b.Reactions != nil && r.GuildID != "" && s.State.User != nil {
			b.Reactions(ctx, s.State.User.ID, r.MessageReaction, false)
		}
	})
	s.AddHandler(func(s *discordgo.Session, r *discordgo.MessageReactionRemove) {
		if b.Reactions != nil && r.GuildID != "" && s.State.User != nil {
			b.Reactions(ctx, s.State.User.ID, r.MessageReaction, true)
		}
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
	ChannelMessageEditComplex(
		m *discordgo.MessageEdit,
		options ...discordgo.RequestOption,
	) (*discordgo.Message, error)
	ChannelMessageDelete(channelID, messageID string, options ...discordgo.RequestOption) error
}

// reply is the answer to one message. Misses are the lines for the
// d[deck name] lookups that found no deck.
type reply struct {
	embeds []*discordgo.MessageEmbed
	misses []string
	menu   []discordgo.MessageComponent
}

func (r reply) empty() bool { return len(r.embeds) == 0 && len(r.misses) == 0 }

func (r reply) content() string { return strings.Join(r.misses, "\n") }

// Answer replies to a message with the cards and decks that it names in
// brackets. It ignores bots, direct messages and servers that turned
// brackets off. A reply with only misses deletes itself after a short time,
// because Discord has no private reply to a chat message.
func (b *Bot) Answer(ctx context.Context, s Sender, m *discordgo.Message) error {
	if m.Author == nil || m.Author.Bot || m.GuildID == "" {
		return nil
	}

	b.replies().seen(m.ID, m.Content)

	r := b.build(ctx, m)
	if r.empty() {
		return nil
	}

	return b.send(s, m, r)
}

func (b *Bot) send(s Sender, m *discordgo.Message, r reply) error {
	sent, err := s.ChannelMessageSendComplex(m.ChannelID, &discordgo.MessageSend{
		Content:         r.content(),
		Embeds:          r.embeds,
		Components:      r.menu,
		Reference:       m.Reference(),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	if err != nil {
		return fmt.Errorf("send the cards: %w", err)
	}

	b.replies().setReply(m.ID, sent.ID, len(r.embeds) > 0)
	b.expire(s, m.ChannelID, m.ID, sent.ID, len(r.embeds) > 0)

	return nil
}

// build finds the cards and decks of a message. It is empty when the
// server turned brackets off.
func (b *Bot) build(ctx context.Context, m *discordgo.Message) reply {
	lookups := Parse(m.Content)
	if len(lookups.Cards) == 0 && len(lookups.Decks) == 0 {
		return reply{}
	}

	settings, err := b.Settings.Get(ctx, m.GuildID)
	if err != nil {
		b.Log.Warn("read the server settings", "error", err)
	}

	if !settings.Brackets {
		return reply{}
	}

	snap := b.Cards.Current()
	loc := b.Cards.Localized(ctx, settings.Language)

	var (
		r     reply
		found []*card.Card
	)

	for _, name := range lookups.Cards {
		if c, ok := snap.Match(name); ok && !slices.Contains(found, c) {
			found = append(found, c)
		}
	}

	if b.Rulings != nil && len(found) > 0 {
		ids := make([]string, len(found))
		for i, c := range found {
			ids[i] = c.ID
		}

		r.menu = rulings.Menu(b.Rulings.Current(), ids, snap.Title)
	}

	switch len(found) {
	case 0:
	case 1:
		r.embeds = append(r.embeds, cards.Embed(snap, found[0], loc))
	default:
		r.embeds = append(r.embeds, cardsEmbed(found, loc))
	}

	deckEmbeds, misses := b.findDecks(ctx, snap, lookups.Decks)
	r.embeds = append(r.embeds, deckEmbeds...)
	r.embeds = r.embeds[:min(len(r.embeds), MaxCards)]
	r.misses = misses

	return r
}

// findDecks finds the deck of each name. A card name that finds nothing
// gets no answer, because many brackets in chat are not card names. A deck
// name gets a miss line, because d[] is always meant as a deck.
func (b *Bot) findDecks(
	ctx context.Context,
	snap *cards.Snapshot,
	names []string,
) (found []*discordgo.MessageEmbed, misses []string) {
	if b.Decks == nil || len(names) == 0 {
		return nil, nil
	}

	ctx, cancel := context.WithTimeout(ctx, deckTimeout)
	defer cancel()

	for _, name := range names {
		q := decks.NameQuery(name)
		if q == "" {
			continue
		}

		r, err := b.Decks.Search(ctx, q, decks.NameCandidates)
		if err != nil {
			b.Log.Warn("search a deck", "error", err)
			misses = append(misses, fmt.Sprintf(
				"I could not search for d[%s] now. Try <%s>", name, decks.SearchURL(q)))

			continue
		}

		if d, ok := decks.PickName(r.Decks, name); ok {
			found = append(found, decks.Embed(d, snap.HouseName))
		} else {
			misses = append(misses, fmt.Sprintf(
				"No deck matches d[%s]. Search: <%s>", name, decks.SearchURL(q)))
		}
	}

	return found, misses
}

// cardsEmbed is one embed for two or more cards: their names as links to
// their gallery pages, and one gallery image of the cards.
func cardsEmbed(found []*card.Card, loc *card.Localized) *discordgo.MessageEmbed {
	lines := make([]string, len(found))
	terms := make([]string, len(found))

	for i, c := range found {
		lines[i] = fmt.Sprintf("[%s](%s%s)", loc.Title(c), cards.GalleryURL, c.ID)
		terms[i] = `n="` + strings.ReplaceAll(c.Title, `"`, "") + `"`
	}

	q := strings.Join(terms, " or ")

	return &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("%d cards", len(found)),
		URL:         gallery.SearchURL(q),
		Description: strings.Join(lines, "\n"),
		Image:       &discordgo.MessageEmbedImage{URL: gallery.GridURL(q)},
	}
}
