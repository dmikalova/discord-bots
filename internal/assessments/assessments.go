// Package assessments posts the rulings that wait for a review in the
// "assessments" forum of each enabled Discord server.
//
// keyforge-learn owns the rulings, the review and the switch of each
// server: an admin turns a server on on the learn servers page. Once a
// minute the bot posts its servers to the learn bot API, and gets back the
// servers that are on and the waiting rulings. Each server keeps at most
// MaxOpen open posts. A post closes when its ruling stops waiting, and opens
// again if the ruling waits again. A judge or an editor gives a verdict on
// the learn site, or with a reaction to the first message of a post: see
// React.
package assessments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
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
	// maxGuilds is the most servers that one Discord request lists. The
	// bot is in far fewer.
	maxGuilds = 200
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
	// Why says how the newest revision came to be.
	Why string `json:"why"`
	// OriginTitle and OriginURL name the source text that a proposal
	// rewrites.
	OriginTitle string `json:"origin_title"`
	OriginURL   string `json:"origin_url"`
	// Label names the ruling in the review, such as "New Commentary".
	Label string `json:"label"`
	// Revision is the number of the newest revision.
	Revision int `json:"revision"`
	// QuestionDiff and AnswerDiff are the word changes of an edit.
	QuestionDiff []DiffPart `json:"question_diff"`
	AnswerDiff   []DiffPart `json:"answer_diff"`
}

// DiffPart is a run of words: "=" for words that stay, "-" for removed
// words and "+" for added words.
type DiffPart struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// Store is the part of the bot store that the poster uses.
type Store interface {
	Posts(ctx context.Context, guildID string) (map[string]store.Post, error)
	PostByThread(ctx context.Context, threadID string) (string, store.Post, error)
	SavePost(ctx context.Context, guildID string, p store.Post) error
}

// Discord is the part of a discordgo session that the poster uses.
type Discord interface {
	UserGuilds(
		limit int,
		beforeID, afterID string,
		withCounts bool,
		options ...discordgo.RequestOption,
	) ([]*discordgo.UserGuild, error)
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
	ChannelMessageEditComplex(
		m *discordgo.MessageEdit,
		options ...discordgo.RequestOption,
	) (*discordgo.Message, error)
	ChannelMessagePin(channelID, messageID string, options ...discordgo.RequestOption) error
	MessageReactionAdd(
		channelID, messageID, emojiID string,
		options ...discordgo.RequestOption,
	) error
	MessageReactionRemove(
		channelID, messageID, emojiID, userID string,
		options ...discordgo.RequestOption,
	) error
}

// Poster keeps the forum posts in step with the waiting rulings.
type Poster struct {
	// URL is the learn bot API. Empty is DefaultURL.
	URL string
	// VerdictURL is the learn bot API of the verdicts. Empty is
	// DefaultVerdictURL.
	VerdictURL string
	// Secret is the bearer secret of the learn bot API.
	Secret  string
	HTTP    *http.Client
	Store   Store
	Discord Discord
	Log     *slog.Logger

	// dropped are the refused reactions that the bot removed, so that their
	// removal events take back nothing.
	mu      sync.Mutex
	dropped map[string]bool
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
	mine, err := p.Discord.UserGuilds(maxGuilds, "", "", false)
	if err != nil {
		return fmt.Errorf("list the servers of the bot: %w", err)
	}

	guilds, items, err := p.sync(ctx, mine)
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

// sync posts the servers of the bot to learn, and returns the servers with
// the assessments on and the waiting rulings.
func (p *Poster) sync(ctx context.Context, mine []*discordgo.UserGuild) ([]string, []Item, error) {
	url := p.URL
	if url == "" {
		url = DefaultURL
	}

	type server struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}

	report := struct {
		Servers []server `json:"servers"`
	}{Servers: make([]server, 0, len(mine))}

	for _, g := range mine {
		report.Servers = append(report.Servers, server{ID: g.ID, Name: g.Name})
	}

	body, err := json.Marshal(report)
	if err != nil {
		return nil, nil, fmt.Errorf("write the server report: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("make the learn request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+p.Secret)
	req.Header.Set("Content-Type", "application/json")

	c := p.HTTP
	if c == nil {
		c = http.DefaultClient
	}

	resp, err := c.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("read the learn API: %w", err)
	}

	var out struct {
		Servers []string `json:"servers"`
		Items   []Item   `json:"items"`
	}

	// The learn API sends about 1 KB for each waiting ruling.
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out)

	if err := resp.Body.Close(); err != nil {
		return nil, nil, fmt.Errorf("close the learn answer: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("read the learn API: status %d", resp.StatusCode)
	}

	if decodeErr != nil {
		return nil, nil, fmt.Errorf("parse the learn API: %w", decodeErr)
	}

	return out.Servers, out.Items, nil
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

	waiting := make(map[string]Item, len(items))
	for _, it := range items {
		waiting[it.ID] = it
	}

	open := 0

	for _, post := range posts {
		if !post.Open {
			continue
		}

		if it, ok := waiting[post.RulingID]; ok {
			open++

			if err := p.refresh(ctx, guildID, post, it); err != nil {
				return err
			}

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

	p.react(th.ID, "", it.Step)

	return p.Store.SavePost(ctx, guildID, store.Post{
		RulingID: it.ID, ThreadID: th.ID, Open: true, Revision: it.Revision, Digest: Digest(it),
		Pinned: p.pin(th.ID), Step: it.Step,
	})
}

// pin pins the first message of a post, so that it is easy to find after a
// long discussion. The ID of the first message of a forum post is the post
// ID. A pin needs the Pin Messages permission: without it the post stays
// unpinned until a later run. It reports whether the pin worked.
func (p *Poster) pin(threadID string) bool {
	if err := p.Discord.ChannelMessagePin(threadID, threadID); err != nil {
		p.Log.Warn("pin the first message of a post", "thread", threadID, "error", err)

		return false
	}

	return true
}

// refresh edits an open post when its title or first message changed, and
// notes a new revision of the ruling in the post.
func (p *Poster) refresh(ctx context.Context, guildID string, post store.Post, it Item) error {
	d := Digest(it)
	if post.Digest == d && post.Revision == it.Revision && post.Pinned && post.Step == it.Step {
		return nil
	}

	if post.Step != it.Step {
		p.react(post.ThreadID, post.Step, it.Step)
		post.Step = it.Step
	}

	if !post.Pinned {
		post.Pinned = p.pin(post.ThreadID)
	}

	oldTitle, oldBody, _ := strings.Cut(post.Digest, ":")
	newTitle, newBody, _ := strings.Cut(d, ":")

	// Discord allows few renames of a channel, so a rename waits for a new
	// title.
	if oldTitle != newTitle {
		if _, err := p.Discord.ChannelEditComplex(post.ThreadID,
			&discordgo.ChannelEdit{Name: Title(it)}); err != nil {
			return fmt.Errorf("rename the post: %w", err)
		}
	}

	if oldBody != newBody {
		body := Body(it)
		if _, err := p.Discord.ChannelMessageEditComplex(&discordgo.MessageEdit{
			Channel: post.ThreadID, ID: post.ThreadID, Content: &body,
			AllowedMentions: noMentions(),
		}); err != nil {
			return fmt.Errorf("edit the first message: %w", err)
		}
	}

	// A post from before the bot kept the revision gets no revision note.
	if post.Revision != 0 && post.Revision != it.Revision {
		_, err := p.Discord.ChannelMessageSendComplex(post.ThreadID, &discordgo.MessageSend{
			Content: Revised(it),
			Reference: &discordgo.MessageReference{
				MessageID: post.ThreadID,
				ChannelID: post.ThreadID,
				GuildID:   guildID,
			},
			AllowedMentions: noMentions(),
		})
		if err != nil {
			return fmt.Errorf("note the new revision: %w", err)
		}
	}

	post.Revision, post.Digest = it.Revision, d

	return p.Store.SavePost(ctx, guildID, post)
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
	if err := p.Store.SavePost(ctx, guildID, post); err != nil {
		return err
	}

	return p.refresh(ctx, guildID, post, it)
}

// Title is the post title: the label and the cards of the ruling, such as
// "New Commentary: Anger".
func Title(it Item) string {
	name := it.Label
	if name == "" {
		name = map[string]string{
			"faq": "FAQ", "ruling": "FFG ruling", "commentary": "Commentary",
		}[it.Kind]
	}

	if name == "" {
		name = "Ruling"
	}

	if len(it.Cards) > 0 {
		name += ": " + strings.Join(it.Cards, ", ")
	}

	return cut(name, maxTitle)
}

// Body is the first message of a post: the step, why the ruling is in the
// review, the changes, the ruling text as a quote, the link to the review
// and the reactions that give a verdict.
func Body(it Item) string {
	head := fmt.Sprintf("Waits for judge approval %d of %d.", it.Approvals+1, it.Needed)
	if it.Step == stepEditor {
		head = "Waits for an editor to publish it."
	}

	if it.Why != "" {
		head += "\n" + it.Why
	}

	if it.OriginTitle != "" {
		head += "\nSource: " + it.OriginTitle
		if it.OriginURL != "" {
			head += " <" + it.OriginURL + ">"
		}
	}

	text := it.Answer
	if it.Question != "" {
		text = "**Q:** " + it.Question + "\n**A:** " + it.Answer
	}

	text = quote(text)

	if d := diffText(it); d != "" {
		text = "**What changes**\n" + d + "\n\n**New text**\n" + text
	}

	tail := "\n\nReview page: <" + it.URL + ">\n" + reactionHelp(it.Step)

	return cut(head+"\n\n"+text, maxMessage-len(tail)) + tail
}

// quote makes each line of s a Discord block quote line.
func quote(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = "> " + l
	}

	return strings.Join(lines, "\n")
}

// Revised is the note of a new revision in a post. The bot sends it as a
// reply to the first message, which shows the revision.
func Revised(it Item) string {
	msg := fmt.Sprintf("Revision %d is up.", it.Revision)
	if d := diffText(it); d != "" {
		msg += "\n\n" + d
	}

	return cut(msg, maxMessage)
}

// Digest is a hash of the title and a hash of the first message of a post,
// joined by a colon.
func Digest(it Item) string {
	return hash(Title(it)) + ":" + hash(Body(it))
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))

	return hex.EncodeToString(sum[:8])
}

// diffText writes the word changes in Discord markdown: removed words
// struck out and added words underlined.
func diffText(it Item) string {
	var lines []string

	if q := diffLine(it.QuestionDiff); q != "" {
		lines = append(lines, "**Q:** "+q)
	}

	if a := diffLine(it.AnswerDiff); a != "" {
		if len(lines) > 0 {
			a = "**A:** " + a
		}

		lines = append(lines, a)
	}

	return strings.Join(lines, "\n")
}

func diffLine(parts []DiffPart) string {
	changed := false

	var b strings.Builder

	for _, p := range parts {
		text := markdownEscaper.Replace(p.Text)
		lead := text[:len(text)-len(strings.TrimLeft(text, " "))]
		trail := text[len(strings.TrimRight(text, " ")):]
		core := strings.TrimSpace(text)

		switch {
		case core == "":
			b.WriteString(text)
		case p.Op == "-":
			changed = true

			b.WriteString(lead + "~~" + core + "~~" + trail)
		case p.Op == "+":
			changed = true

			b.WriteString(lead + "__" + core + "__" + trail)
		default:
			b.WriteString(text)
		}
	}

	if !changed {
		return ""
	}

	return b.String()
}

// markdownEscaper keeps the marks of Discord markdown in a text as text.
var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, ">", `\>`,
)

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
