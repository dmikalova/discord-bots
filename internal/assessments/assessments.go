// Package assessments posts the rulings that wait for a review in the
// "assessments" forum of each enabled Discord server.
//
// Codex (keyforge-codex) owns the rulings, the review and the switch of
// each server: an admin turns a server on on the Codex servers page. Once a
// minute the bot posts its servers to the Codex bot API, and gets back the
// servers that are on and the waiting rulings. Each server keeps at most
// MaxOpen open posts. A post closes when its ruling stops waiting, and opens
// again if the ruling waits again. A judge or an editor gives a verdict on
// the Codex site, or with a reaction to the first message of a post: see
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
	"maps"
	"net/http"
	"slices"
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

// DefaultURL is the Codex bot API of the waiting rulings.
const DefaultURL = "https://codex.keyforge.cards/api/bot/assessments"

// Discord limits.
const (
	maxTitle   = 100
	maxMessage = 2000
	// archiveAfter is the auto-archive time of a post in minutes: one week.
	archiveAfter = 10080
	// maxGuilds is the most servers that one Discord request lists. The
	// bot is in far fewer.
	maxGuilds = 200
	// maxBody bounds the Codex answer.
	maxBody = 8 << 20
)

// Item is one ruling that waits for a review, as the Codex API gives it.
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
	// Reactions are the verdicts on the newest revision that reactions
	// gave. A reaction of a person without one goes.
	Reactions []Reaction `json:"reactions"`
	// Images are the image URLs of the cards. The first message attaches
	// them.
	Images []string `json:"images"`
}

// Reaction is a verdict of a Discord user that holds.
type Reaction struct {
	DiscordID string `json:"discord_id"`
	Role      string `json:"role"`
	Verdict   string `json:"verdict"`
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
	MessageReactions(
		channelID, messageID, emojiID string,
		limit int,
		beforeID, afterID string,
		options ...discordgo.RequestOption,
	) ([]*discordgo.User, error)
	ThreadMemberAdd(threadID, memberID string, options ...discordgo.RequestOption) error
	GuildThreadsActive(
		guildID string,
		options ...discordgo.RequestOption,
	) (*discordgo.ThreadsList, error)
}

// Poster keeps the forum posts in step with the waiting rulings.
type Poster struct {
	// URL is the Codex bot API. Empty is DefaultURL.
	URL string
	// VerdictURL is the Codex bot API of the verdicts. Empty is
	// DefaultVerdictURL.
	VerdictURL string
	// Secret is the bearer secret of the Codex bot API.
	Secret  string
	HTTP    *http.Client
	Store   Store
	Discord Discord
	Log     *slog.Logger

	// lastTag and last are the ETag and the answer of the last Codex
	// answer. Codex answers 304 with no body while the answer stays the
	// same, which saves the transfer of each poll. Only Once uses them.
	lastTag string
	last    answer

	// posts are the posts of each server by ruling ID, as the store has
	// them. A run with no change then reads nothing from the database. Only
	// Once uses them.
	posts map[string]map[string]store.Post

	// dropped are the refused reactions that the bot removed, so that their
	// removal events take back nothing.
	mu      sync.Mutex
	dropped map[string]bool

	// pinTried is the time of the last failed pin of each post. Only Once
	// uses it. now is time.Now, or a test clock.
	pinTried map[string]time.Time
	now      func() time.Time
}

// pinRetry is the wait after a failed pin. A pin fails until a server admin
// gives the bot the Pin Messages permission, so a retry each run is wasted.
const pinRetry = time.Hour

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

// Once brings the posts of every enabled server in step with the Codex API.
func (p *Poster) Once(ctx context.Context) error {
	mine, err := p.Discord.UserGuilds(maxGuilds, "", "", false)
	if err != nil {
		return fmt.Errorf("list the servers of the bot: %w", err)
	}

	open, err := p.openRulings(ctx, mine)
	if err != nil {
		return err
	}

	guilds, ans, err := p.sync(ctx, mine, open)
	if err != nil {
		return err
	}

	var errs []error

	for _, g := range guilds {
		if err := p.guild(ctx, g, ans); err != nil {
			errs = append(errs, fmt.Errorf("server %s: %w", g, err))
		}
	}

	return errors.Join(errs...)
}

// openRulings returns the rulings of the open posts in the servers of the
// bot: Codex gives the status of each one that no longer waits.
func (p *Poster) openRulings(ctx context.Context, mine []*discordgo.UserGuild) ([]string, error) {
	open := []string{}

	for _, g := range mine {
		posts, err := p.postsOf(ctx, g.ID)
		if err != nil {
			return nil, err
		}

		for _, post := range posts {
			if post.Open && !slices.Contains(open, post.RulingID) {
				open = append(open, post.RulingID)
			}
		}
	}

	return open, nil
}

// postsOf returns a copy of the posts of a server by ruling ID. It reads the
// store only for a server that it does not keep.
func (p *Poster) postsOf(ctx context.Context, guildID string) (map[string]store.Post, error) {
	if posts, ok := p.posts[guildID]; ok {
		return maps.Clone(posts), nil
	}

	posts, err := p.Store.Posts(ctx, guildID)
	if err != nil {
		return nil, err
	}

	if p.posts == nil {
		p.posts = map[string]map[string]store.Post{}
	}

	p.posts[guildID] = posts

	return maps.Clone(posts), nil
}

// savePost writes a post to the store, then to the kept posts.
func (p *Poster) savePost(ctx context.Context, guildID string, post store.Post) error {
	if err := p.Store.SavePost(ctx, guildID, post); err != nil {
		return err
	}

	if posts, ok := p.posts[guildID]; ok {
		posts[post.RulingID] = post
	}

	return nil
}

// answer is the answer of the Codex API: the servers with the assessments
// on, the waiting rulings, and the status of each open ruling that no
// longer waits.
type answer struct {
	Servers []string          `json:"servers"`
	Items   []Item            `json:"items"`
	Closed  map[string]string `json:"closed"`
	// Followers are the Discord accounts of the judges and the editors who
	// opted in on Codex. Each open post has them as members, so that it shows
	// in their lists.
	Followers []string `json:"followers"`
}

// sync posts the servers of the bot and the rulings of its open posts to
// Codex, and returns the servers with the assessments on and the answer.
func (p *Poster) sync(
	ctx context.Context, mine []*discordgo.UserGuild, open []string,
) ([]string, answer, error) {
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
		Open    []string `json:"open"`
	}{Servers: make([]server, 0, len(mine)), Open: open}

	for _, g := range mine {
		report.Servers = append(report.Servers, server{ID: g.ID, Name: g.Name})
	}

	body, err := json.Marshal(report)
	if err != nil {
		return nil, answer{}, fmt.Errorf("write the server report: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, answer{}, fmt.Errorf("make the Codex request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+p.Secret)
	req.Header.Set("Content-Type", "application/json")

	if p.lastTag != "" {
		req.Header.Set("If-None-Match", p.lastTag)
	}

	resp, err := p.client().Do(req)
	if err != nil {
		return nil, answer{}, fmt.Errorf("read the Codex API: %w", err)
	}

	if resp.StatusCode == http.StatusNotModified {
		if err := resp.Body.Close(); err != nil {
			return nil, answer{}, fmt.Errorf("close the Codex answer: %w", err)
		}

		return p.last.Servers, p.last, nil
	}

	var out answer

	// The Codex API sends about 1 KB for each waiting ruling.
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out)

	if err := resp.Body.Close(); err != nil {
		return nil, answer{}, fmt.Errorf("close the Codex answer: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, answer{}, fmt.Errorf("read the Codex API: status %d", resp.StatusCode)
	}

	if decodeErr != nil {
		return nil, answer{}, fmt.Errorf("parse the Codex API: %w", decodeErr)
	}

	p.lastTag, p.last = resp.Header.Get("ETag"), out

	// A new answer is when the posts change. Read them again, so that a
	// write of another instance during a rollout shows.
	p.posts = nil

	return out.Servers, out, nil
}

// guild closes the posts of the rulings that stopped waiting, then opens
// posts for the first waiting rulings up to MaxOpen.
func (p *Poster) guild(ctx context.Context, guildID string, ans answer) error {
	items := ans.Items

	forum, err := p.forum(guildID)
	if err != nil || forum == "" {
		return err
	}

	posts, err := p.postsOf(ctx, guildID)
	if err != nil {
		return err
	}

	waiting := make(map[string]Item, len(items))
	for _, it := range items {
		waiting[it.ID] = it
	}

	open := 0
	active := p.active(guildID)

	for _, post := range posts {
		if !post.Open {
			continue
		}

		if it, ok := waiting[post.RulingID]; ok {
			open++

			if err := p.wake(post.ThreadID, active); err != nil {
				return err
			}

			if err := p.refresh(ctx, guildID, post, it, ans.Followers); err != nil {
				return err
			}

			continue
		}

		if err := p.close(ctx, guildID, post, ans.Closed[post.RulingID]); err != nil {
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
			err = p.reopen(ctx, guildID, post, it, ans.Followers)
		default:
			err = p.create(ctx, guildID, forum, it, ans.Followers)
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

func (p *Poster) create(
	ctx context.Context, guildID, forum string, it Item, followers []string,
) error {
	th, err := p.Discord.ForumThreadStartComplex(forum,
		&discordgo.ThreadStart{Name: Title(it), AutoArchiveDuration: archiveAfter},
		&discordgo.MessageSend{
			Content: Body(it), AllowedMentions: noMentions(), Files: p.cardFiles(ctx, it),
		},
	)
	if err != nil {
		return fmt.Errorf("start a post: %w", err)
	}

	p.react(th.ID, "", it.Step)
	p.follow(th.ID, followers)

	return p.savePost(ctx, guildID, store.Post{
		RulingID: it.ID, ThreadID: th.ID, Open: true, Revision: it.Revision,
		Digest: postDigest(it, followers),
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

// retryPin pins the first message of a post, at most once in pinRetry after
// a failed pin. It reports whether the pin worked.
func (p *Poster) retryPin(threadID string) bool {
	now := time.Now
	if p.now != nil {
		now = p.now
	}

	if t, ok := p.pinTried[threadID]; ok && now().Sub(t) < pinRetry {
		return false
	}

	if p.pin(threadID) {
		delete(p.pinTried, threadID)

		return true
	}

	if p.pinTried == nil {
		p.pinTried = map[string]time.Time{}
	}

	p.pinTried[threadID] = now()

	return false
}

// refresh edits an open post when its title or first message changed, and
// notes a new revision of the ruling in the post.
func (p *Poster) refresh(
	ctx context.Context, guildID string, post store.Post, it Item, followers []string,
) error {
	d := postDigest(it, followers)
	if post.Digest == d && post.Revision == it.Revision && post.Step == it.Step {
		// Save only a pin that worked: an unchanged post needs no write.
		if post.Pinned || !p.retryPin(post.ThreadID) {
			return nil
		}

		post.Pinned = true

		return p.savePost(ctx, guildID, post)
	}

	if post.Step != it.Step {
		p.react(post.ThreadID, post.Step, it.Step)
		post.Step = it.Step
	}

	oldParts := strings.Split(post.Digest, ":")
	newParts := strings.Split(d, ":")

	// A verdict went away: an edit on the site, or a verdict taken back.
	// A post from before the bot kept the reactions knows only its count.
	switch {
	case post.Revision != 0 && post.Revision != it.Revision:
		p.prune(post.ThreadID, it, true)
	case len(oldParts) < 3:
		p.prune(post.ThreadID, it, false)
	case oldParts[2] != newParts[2]:
		p.prune(post.ThreadID, it, true)
	}

	if !post.Pinned {
		post.Pinned = p.retryPin(post.ThreadID)
	}

	oldTitle, oldBody := oldParts[0], ""
	if len(oldParts) > 1 {
		oldBody = oldParts[1]
	}

	newTitle, newBody := newParts[0], newParts[1]

	// A post from before the followers, or a new judge or editor.
	if len(oldParts) < 4 || oldParts[3] != newParts[3] {
		p.follow(post.ThreadID, followers)
	}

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
		files := p.cardFiles(ctx, it)

		if _, err := p.Discord.ChannelMessageEditComplex(&discordgo.MessageEdit{
			Channel: post.ThreadID, ID: post.ThreadID, Content: &body,
			AllowedMentions: noMentions(), Files: files, Attachments: keep(files),
		}); err != nil {
			return fmt.Errorf("edit the first message: %w", err)
		}
	}

	// A post from before the bot kept the revision gets no revision note.
	if post.Revision != 0 && post.Revision != it.Revision {
		_, err := p.Discord.ChannelMessageSendComplex(post.ThreadID, &discordgo.MessageSend{
			Content:         Revised(it, postLink(guildID, post.ThreadID)),
			AllowedMentions: noMentions(),
		})
		if err != nil {
			return fmt.Errorf("note the new revision: %w", err)
		}
	}

	post.Revision, post.Digest = it.Revision, d

	return p.savePost(ctx, guildID, post)
}

// closeNotes are the last messages of a post by the status of its ruling.
var closeNotes = map[string]string{
	"published": "This ruling has been published.",
	"withdrawn": "This ruling has been withdrawn.",
	"deleted":   "This ruling has been deleted.",
	"duplicate": "This ruling is a duplicate of another ruling. The post is closed.",
	"draft":     "A reviewer asked for changes. The post opens again with the next revision.",
}

// CloseNote is the last message of a post whose ruling has the status.
func CloseNote(status string) string {
	if n, ok := closeNotes[status]; ok {
		return n
	}

	return "This ruling no longer waits for a review. The post is closed."
}

func (p *Poster) close(ctx context.Context, guildID string, post store.Post, status string) error {
	// A note before the archive: an archived post takes no message.
	_, err := p.Discord.ChannelMessageSendComplex(post.ThreadID, &discordgo.MessageSend{
		Content:         CloseNote(status),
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

	return p.savePost(ctx, guildID, post)
}

func (p *Poster) reopen(
	ctx context.Context, guildID string, post store.Post, it Item, followers []string,
) error {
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
	if err := p.savePost(ctx, guildID, post); err != nil {
		return err
	}

	return p.refresh(ctx, guildID, post, it, followers)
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

// postLink is the link to the first message of a post.
func postLink(guildID, threadID string) string {
	return "https://discord.com/channels/" + guildID + "/" + threadID + "/" + threadID
}

// Revised is the note of a new revision in a post: a link to the first
// message, which shows it, and the word changes.
func Revised(it Item, link string) string {
	msg := fmt.Sprintf("[Revision %d is up.](<%s>)", it.Revision, link)
	if d := diffText(it); d != "" {
		msg += "\n\n" + d
	}

	return cut(msg, maxMessage)
}

// Digest is a hash of the title, a hash of the first message of a post with
// its card images and a hash of the reactions that hold, joined by colons.
func Digest(it Item) string {
	keys := make([]string, 0, len(it.Reactions))
	for _, r := range it.Reactions {
		keys = append(keys, r.DiscordID+" "+r.Role+" "+r.Verdict)
	}

	slices.Sort(keys)

	body := Body(it)
	if len(it.Images) > 0 {
		body += "\n" + strings.Join(it.Images, "\n")
	}

	return hash(Title(it)) + ":" + hash(body) + ":" + hash(strings.Join(keys, "\n"))
}

// postDigest is the Digest of a post with a hash of its followers.
func postDigest(it Item, followers []string) string {
	return Digest(it) + ":" + hash(strings.Join(followers, "\n"))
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
