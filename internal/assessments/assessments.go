// Package assessments posts the rulings that wait for a review in the
// "assessments" forum of each enabled Discord server.
//
// keyforge-learn owns the rulings and the review. The bot reads the waiting
// rulings from the learn bot API once a minute. Each server keeps at most
// MaxOpen open posts. A post closes when its ruling stops waiting, and opens
// again if the ruling waits again. The verdicts stay on the learn site.
package assessments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

// ForumName is the name of the forum channel that gets the posts.
const ForumName = "assessments"

// MaxOpen is the most open posts in one server.
const MaxOpen = 10

// Interval is the time between two runs.
const Interval = time.Minute

// DefaultURL is the learn bot API of the waiting rulings.
const DefaultURL = "https://learn.keyforge.cards/api/bot/assessments"

// Discord limits.
const (
	maxTitle   = 100
	maxMessage = 2000
	// archiveAfter is the auto-archive time of a post in minutes: one week.
	archiveAfter = 10080
	// maxBody bounds the learn answer.
	maxBody = 8 << 20
)

// Item is one ruling that waits for a review, as the learn API gives it.
type Item struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Status    string   `json:"status"`
	Step      string   `json:"step"`
	Approvals int      `json:"approvals"`
	Needed    int      `json:"needed"`
	Question  string   `json:"question"`
	Answer    string   `json:"answer"`
	Cards     []string `json:"cards"`
	URL       string   `json:"url"`
}

// Store is the part of the bot store that the poster uses.
type Store interface {
	AssessmentGuilds(ctx context.Context) ([]string, error)
	Posts(ctx context.Context, guildID string) (map[string]store.Post, error)
	SavePost(ctx context.Context, guildID string, p store.Post) error
}

// Discord is the part of a discordgo session that the poster uses.
type Discord interface {
	GuildChannels(guildID string, options ...discordgo.RequestOption) ([]*discordgo.Channel, error)
	ForumThreadStartComplex(
		channelID string,
		threadData *discordgo.ThreadStart,
		messageData *discordgo.MessageSend,
		options ...discordgo.RequestOption,
	) (*discordgo.Channel, error)
	ChannelMessageSendComplex(
		channelID string,
		data *discordgo.MessageSend,
		options ...discordgo.RequestOption,
	) (*discordgo.Message, error)
	ChannelEditComplex(
		channelID string,
		data *discordgo.ChannelEdit,
		options ...discordgo.RequestOption,
	) (*discordgo.Channel, error)
}

// Poster keeps the forum posts in step with the waiting rulings.
type Poster struct {
	// URL is the learn bot API. Empty is DefaultURL.
	URL string
	// Secret is the bearer secret of the learn bot API.
	Secret  string
	HTTP    *http.Client
	Store   Store
	Discord Discord
	Log     *slog.Logger
}

// Run posts once a minute until ctx ends. A failed run waits for the next.
func (p *Poster) Run(ctx context.Context) error {
	t := time.NewTicker(Interval)
	defer t.Stop()

	for {
		if err := p.Once(ctx); err != nil && ctx.Err() == nil {
			p.Log.Warn("post the assessments", "error", err)
		}

		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Once brings the posts of every enabled server in step with the learn API.
func (p *Poster) Once(ctx context.Context) error {
	guilds, err := p.Store.AssessmentGuilds(ctx)
	if err != nil || len(guilds) == 0 {
		return err
	}

	items, err := p.fetch(ctx)
	if err != nil {
		return err
	}

	var errs []error

	for _, g := range guilds {
		if err := p.guild(ctx, g, items); err != nil {
			errs = append(errs, fmt.Errorf("server %s: %w", g, err))
		}
	}

	return errors.Join(errs...)
}

func (p *Poster) fetch(ctx context.Context) ([]Item, error) {
	url := p.URL
	if url == "" {
		url = DefaultURL
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("make the learn request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+p.Secret)

	c := p.HTTP
	if c == nil {
		c = http.DefaultClient
	}

	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read the learn API: %w", err)
	}
	var out struct {
		Items []Item `json:"items"`
	}

	// The learn API sends about 1 KB for each waiting ruling.
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out)

	if err := resp.Body.Close(); err != nil {
		return nil, fmt.Errorf("close the learn answer: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read the learn API: status %d", resp.StatusCode)
	}

	if decodeErr != nil {
		return nil, fmt.Errorf("parse the learn API: %w", decodeErr)
	}

	return out.Items, nil
}

// guild closes the posts of the rulings that stopped waiting, then opens
// posts for the first waiting rulings up to MaxOpen.
func (p *Poster) guild(ctx context.Context, guildID string, items []Item) error {
	forum, err := p.forum(guildID)
	if err != nil || forum == "" {
		return err
	}

	posts, err := p.Store.Posts(ctx, guildID)
	if err != nil {
		return err
	}

	waiting := make(map[string]bool, len(items))
	for _, it := range items {
		waiting[it.ID] = true
	}

	open := 0

	for _, post := range posts {
		if !post.Open {
			continue
		}

		if waiting[post.RulingID] {
			open++

			continue
		}

		if err := p.close(ctx, guildID, post); err != nil {
			return err
		}
	}

	for _, it := range items {
		if open >= MaxOpen {
			break
		}

		post, ok := posts[it.ID]

		switch {
		case ok && post.Open:
			continue
		case ok:
			err = p.reopen(ctx, guildID, post, it)
		default:
			err = p.create(ctx, guildID, forum, it)
		}

		if err != nil {
			return err
		}

		open++
	}

	return nil
}

// forum returns the ID of the forum named ForumName, or "" if the server has
// none.
func (p *Poster) forum(guildID string) (string, error) {
	chans, err := p.Discord.GuildChannels(guildID)
	if err != nil {
		return "", fmt.Errorf("list the channels: %w", err)
	}

	for _, c := range chans {
		if c.Type == discordgo.ChannelTypeGuildForum && strings.EqualFold(c.Name, ForumName) {
			return c.ID, nil
		}
	}

	return "", nil
}

func (p *Poster) create(ctx context.Context, guildID, forum string, it Item) error {
	th, err := p.Discord.ForumThreadStartComplex(forum,
		&discordgo.ThreadStart{Name: Title(it), AutoArchiveDuration: archiveAfter},
		&discordgo.MessageSend{Content: Body(it), AllowedMentions: noMentions()},
	)
	if err != nil {
		return fmt.Errorf("start a post: %w", err)
	}

	return p.Store.SavePost(ctx, guildID, store.Post{RulingID: it.ID, ThreadID: th.ID, Open: true})
}

func (p *Poster) close(ctx context.Context, guildID string, post store.Post) error {
	// A note before the archive: an archived post takes no message.
	_, err := p.Discord.ChannelMessageSendComplex(post.ThreadID, &discordgo.MessageSend{
		Content:         "This ruling no longer waits for a review. The post is closed.",
		AllowedMentions: noMentions(),
	})
	if err != nil {
		return fmt.Errorf("note the close: %w", err)
	}

	yes := true
	if _, err := p.Discord.ChannelEditComplex(post.ThreadID,
		&discordgo.ChannelEdit{Archived: &yes, Locked: &yes}); err != nil {
		return fmt.Errorf("close the post: %w", err)
	}

	post.Open = false

	return p.Store.SavePost(ctx, guildID, post)
}

func (p *Poster) reopen(ctx context.Context, guildID string, post store.Post, it Item) error {
	no := false
	if _, err := p.Discord.ChannelEditComplex(post.ThreadID,
		&discordgo.ChannelEdit{Archived: &no, Locked: &no}); err != nil {
		return fmt.Errorf("open the post: %w", err)
	}

	_, err := p.Discord.ChannelMessageSendComplex(post.ThreadID, &discordgo.MessageSend{
		Content:         "This ruling waits for a review again.\n\n" + Body(it),
		AllowedMentions: noMentions(),
	})
	if err != nil {
		return fmt.Errorf("note the reopen: %w", err)
	}

	post.Open = true

	return p.Store.SavePost(ctx, guildID, post)
}

// Title is the post title: the kind and the cards of the ruling.
func Title(it Item) string {
	name := map[string]string{
		"faq": "FAQ", "ruling": "FFG ruling", "commentary": "Commentary",
	}[it.Kind]
	if name == "" {
		name = "Ruling"
	}

	if len(it.Cards) > 0 {
		name += ": " + strings.Join(it.Cards, ", ")
	}

	return cut(name, maxTitle)
}

// Body is the first message of a post: the step, the ruling text and the
// link to the review.
func Body(it Item) string {
	step := fmt.Sprintf("Waits for judge approval %d of %d.", it.Approvals+1, it.Needed)
	if it.Step == "editor" {
		step = "Waits for an editor to publish it."
	}

	link := "\n\nGive your verdict on the review page: <" + it.URL + ">"

	text := it.Answer
	if it.Question != "" {
		text = "**Q:** " + it.Question + "\n**A:** " + it.Answer
	}

	return cut(step+"\n\n"+text, maxMessage-len(link)) + link
}

// cut shortens s to at most n bytes on a rune boundary, with an ellipsis.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}

	const dots = "…"

	s = s[:n-len(dots)]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}

	return s + dots
}

func noMentions() *discordgo.MessageAllowedMentions {
	return &discordgo.MessageAllowedMentions{}
}
