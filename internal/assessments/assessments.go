// Package assessments posts the rulings that wait for a review in the
// "codex-manager" forum of each enabled Discord server.
//
// Codex (keyforge-codex) owns the rulings, the review and the switch of
// each server: an admin turns a server on on the Codex servers page. Once a
// minute the bot posts its servers and posts to the Codex bot API, and gets
// back the servers that are on, the waiting rulings and the rulings that
// ended. Each server keeps at most MaxOpen open posts. A post closes when its
// ruling stops waiting. A ruling that waits again gets a new post. A judge or
// an editor gives a verdict on the Codex site only.
package assessments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

// ForumName is the name of the forum channel that gets the posts. Case, spaces
// and dashes do not matter: "Codex Manager" is "codex-manager". The old name
// "assessments" is not looked for any more.
const ForumName = "codex-manager"

// MaxOpen is the most open posts in one server. Posts that are open above it
// stay open until they close, and no new post starts until fewer are open.
const MaxOpen = 5

// MigrateBatch is the most old posts that one run rewrites in one server.
const MigrateBatch = 3

// MaxLegacy is the most closed posts that one request asks Codex for.
const MaxLegacy = 25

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
	// renameLimit is the most renames of one thread in renameWindow.
	renameLimit  = 2
	renameWindow = 10 * time.Minute
	// maxTags is the most tags of a forum.
	maxTags = 20
)

// tagRetry is the wait after a failed change of the forum tags. Tags need the
// Manage Channels permission, so a retry each run is wasted.
const tagRetry = time.Hour

// Item is one ruling, as the Codex API gives it.
type Item struct {
	ID        string   `json:"id"`
	Status    string   `json:"status"`
	Step      string   `json:"step"`
	Approvals int      `json:"approvals"`
	Needed    int      `json:"needed"`
	Question  string   `json:"question"`
	Answer    string   `json:"answer"`
	Cards     []string `json:"cards"`
	URL       string   `json:"url"`
	// Label names the ruling in the review, such as "Edit Commentary".
	Label string `json:"label"`
	// Revision is the number of the newest revision.
	Revision int `json:"revision"`
	// QuestionDiff and AnswerDiff are the word changes of an edit.
	QuestionDiff []DiffPart `json:"question_diff"`
	AnswerDiff   []DiffPart `json:"answer_diff"`
	// Images are the image URLs of the cards. The first message attaches
	// them.
	Images []string `json:"images"`

	// Change is what the proposal does: new, edit, delete, withdraw or merge.
	Change string `json:"change"`
	// Title is the entry title, as the review page shows it.
	Title string `json:"title"`
	// StatusLabel is the status chip of the review page, such as "Draft".
	StatusLabel string `json:"status_label"`
	// Approvers are the judges who approved the newest revision.
	Approvers []string `json:"approvers"`
	// Revisions is the number of revisions.
	Revisions int `json:"revisions"`
	// Author is the author of the newest revision.
	Author string `json:"author"`
	// Note is the open note, and NoteAuthor its author.
	Note       string `json:"note"`
	NoteAuthor string `json:"note_author"`
	// Asks are the open asks for changes of the newest revision.
	Asks []Ask `json:"asks"`
	// Source and SourceURL are the source of the newest revision.
	Source    string `json:"source"`
	SourceURL string `json:"source_url"`
	// Sources are the sources of the newest revision, each with a link. Without
	// them the post shows Source and SourceURL.
	Sources []SourceLink `json:"sources"`
	// Similar is the highest percent of the same words in another record.
	Similar    int    `json:"similar"`
	SimilarURL string `json:"similar_url"`
	// OriginalURL is the record that a merge goes into.
	OriginalURL string `json:"original_url"`
	// Outcome is how an ended ruling ended: published, merged, deleted,
	// withdrawn or cancelled. Only the ended rulings have it.
	Outcome string `json:"outcome"`
}

// Ask is an open "asked for changes" verdict.
type Ask struct {
	Name string `json:"name"`
	Note string `json:"note"`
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
	ChannelMessageDelete(channelID, messageID string, options ...discordgo.RequestOption) error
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
	Channel(channelID string, options ...discordgo.RequestOption) (*discordgo.Channel, error)
	MessageReactionsRemoveEmoji(
		channelID, messageID, emojiID string,
		options ...discordgo.RequestOption,
	) error
	ThreadMemberAdd(threadID, memberID string, options ...discordgo.RequestOption) error
	GuildThreadsActive(
		guildID string,
		options ...discordgo.RequestOption,
	) (*discordgo.ThreadsList, error)
	// RequestWithBucketID and RequestRaw send the edit that converts a message
	// to V2, which needs a content of null.
	RequestWithBucketID(
		method, urlStr string, data any, bucketID string, options ...discordgo.RequestOption,
	) ([]byte, error)
	RequestRaw(
		method, urlStr, contentType string, b []byte, bucketID string, sequence int,
		options ...discordgo.RequestOption,
	) ([]byte, error)
}

// noRetry makes a request return a rate limit error at once. discordgo would
// sleep for the whole retry_after and then retry, which can stall the poster
// for many minutes. The poster keeps the pause itself.
var noRetry = discordgo.WithRetryOnRatelimit(false)

// Poster keeps the forum posts in step with the waiting rulings.
type Poster struct {
	// URL is the Codex bot API. Empty is DefaultURL.
	URL string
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

	// ready are the servers that had a forum in the last run. asked are the
	// closed rulings that the last request put in legacy.
	ready map[string]bool
	asked map[string]bool

	// pinTried is the time of the last failed pin of each post. Only Once
	// uses it. now is time.Now, or a test clock.
	pinTried map[string]time.Time
	// imageTried is the time of the last card image that failed for a reason
	// that may pass, for each post.
	imageTried map[string]time.Time
	// deferredAt is the time that a V2 edit of a post first waited for its images.
	deferredAt map[string]time.Time
	// forumSeen is the forum that the poster logged for each server, and noForum
	// the servers whose missing forum it logged.
	forumSeen map[string]string
	noForum   map[string]bool
	// parents are the forums of the active threads, by thread ID.
	parents map[string]string
	now     func() time.Time

	// pause is the time until which the poster leaves a thread or a forum
	// alone, after Discord limited the rate.
	pause map[string]time.Time
	// renames are the times of the last renames of each thread.
	renames map[string][]time.Time
	// tagWarned are the forums whose tag failure the poster logged.
	tagWarned map[string]bool
	// reactWarned is true once the poster logged a refused removal of the
	// emoji votes.
	reactWarned bool
	// followWarned are the posts whose failed follower add the poster logged.
	followWarned map[string]bool
}

// pinRetry is the wait after a failed pin. A pin fails until a server admin
// gives the bot the Pin Messages permission, so a retry each run is wasted.
const pinRetry = time.Hour

// errLimited is a call that Discord limited. The poster paused the thread or
// the forum, and a later run retries.
var errLimited = errors.New("limited by Discord")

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

func (p *Poster) clock() time.Time {
	if p.now != nil {
		return p.now()
	}

	return time.Now()
}

// Once brings the posts of every enabled server in step with the Codex API.
func (p *Poster) Once(ctx context.Context) error {
	mine, err := p.Discord.UserGuilds(maxGuilds, "", "", false, noRetry)
	if err != nil {
		return fmt.Errorf("list the servers of the bot: %w", err)
	}

	req, err := p.request(ctx, mine)
	if err != nil {
		return err
	}

	guilds, ans, err := p.sync(ctx, req)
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

// postRef is a post as the request to Codex reports it.
type postRef struct {
	RulingID string `json:"ruling_id"`
	GuildID  string `json:"guild_id"`
	ThreadID string `json:"thread_id"`
	Open     bool   `json:"open"`
}

type server struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// request is the body of the request to Codex.
type request struct {
	Servers []server  `json:"servers"`
	Open    []string  `json:"open"`
	Legacy  []string  `json:"legacy"`
	Posts   []postRef `json:"posts"`
}

// request lists the servers of the bot, the rulings of the open posts, the
// rulings of the closed posts to rewrite and every post.
func (p *Poster) request(ctx context.Context, mine []*discordgo.UserGuild) (request, error) {
	req := request{
		Servers: make([]server, 0, len(mine)),
		Open:    []string{},
		Legacy:  []string{},
		Posts:   []postRef{},
	}

	waiting := map[string]bool{}
	for _, it := range p.last.Items {
		waiting[it.ID] = true
	}

	var lists [][]string

	for _, g := range mine {
		req.Servers = append(req.Servers, server{ID: g.ID, Name: g.Name})

		posts, err := p.postsOf(ctx, g.ID)
		if err != nil {
			return request{}, err
		}

		var old []string

		for _, id := range slices.Sorted(maps.Keys(posts)) {
			post := posts[id]
			req.Posts = append(req.Posts, postRef{
				RulingID: id, GuildID: g.ID, ThreadID: post.ThreadID, Open: post.Open,
			})

			switch {
			case post.Open:
				if !slices.Contains(req.Open, id) {
					req.Open = append(req.Open, id)
				}
			case needsRewrite(post) && !p.lockedRecently(post) && p.ready[g.ID] && !waiting[id]:
				old = append(old, id)
			}
		}

		lists = append(lists, old)
	}

	req.Legacy = interleave(lists, MaxLegacy)

	p.asked = map[string]bool{}
	for _, id := range req.Legacy {
		p.asked[id] = true
	}

	return req, nil
}

// interleave takes one ruling of each list in turn, up to n rulings, so that
// no server starves the others.
func interleave(lists [][]string, n int) []string {
	out := []string{}

	for i := 0; len(out) < n; i++ {
		more := false

		for _, l := range lists {
			if i < len(l) {
				more = true

				if !slices.Contains(out, l[i]) && len(out) < n {
					out = append(out, l[i])
				}
			}
		}

		if !more {
			break
		}
	}

	return out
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
// on, the waiting rulings, and the rulings that ended.
type answer struct {
	Servers []string `json:"servers"`
	Items   []Item   `json:"items"`
	// Closed is the status of each open ruling that no longer waits. Codex
	// keeps it for the old bot.
	Closed map[string]string `json:"closed"`
	// Ended is the ruling of each open or legacy ruling that does not wait.
	Ended map[string]Item `json:"ended"`
	// Followers are the Discord accounts of the judges and the editors who
	// opted in on Codex. Each open post has them as members, so that it shows
	// in their lists.
	Followers []string `json:"followers"`
}

// sync posts the servers and the posts of the bot to Codex, and returns the
// servers with the assessments on and the answer.
func (p *Poster) sync(ctx context.Context, report request) ([]string, answer, error) {
	url := p.URL
	if url == "" {
		url = DefaultURL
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

	// The Codex API sends about 1 KB for each ruling.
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

// paused reports whether the poster leaves the scope alone: Discord limited
// the rate of its thread or forum.
func (p *Poster) paused(scope string) bool {
	return p.clock().Before(p.pause[scope])
}

// limited turns a rate limit error of Discord into a pause of the scope and
// errLimited. Any other error stays as it is.
func (p *Poster) limited(scope string, err error) error {
	var rl *discordgo.RateLimitError
	if !errors.As(err, &rl) {
		return err
	}

	wait := rl.RetryAfter
	if p.pause == nil {
		p.pause = map[string]time.Time{}
	}

	p.pause[scope] = p.clock().Add(wait)
	p.Log.Warn("Discord limited the rate", "scope", scope, "wait", wait.String(), "route", rl.URL)

	return fmt.Errorf("%w: %s for %s", errLimited, scope, wait)
}

// canRename reports whether a thread may be renamed now: Discord allows two
// renames of a thread in ten minutes.
func (p *Poster) canRename(threadID string) bool {
	now := p.clock()
	kept := slices.DeleteFunc(slices.Clone(p.renames[threadID]), func(t time.Time) bool {
		return now.Sub(t) >= renameWindow
	})

	if len(kept) == 0 {
		delete(p.renames, threadID)
	} else {
		p.renames[threadID] = kept
	}

	return len(kept) < renameLimit
}

func (p *Poster) noteRename(threadID string) {
	if p.renames == nil {
		p.renames = map[string][]time.Time{}
	}

	p.renames[threadID] = append(p.renames[threadID], p.clock())
}

// sameName reports whether a channel name is the name, with the case, the
// spaces and the dashes ignored.
func sameName(channel, name string) bool {
	split := func(s string) []string {
		return strings.FieldsFunc(
			strings.ToLower(s),
			func(r rune) bool { return r == ' ' || r == '-' },
		)
	}

	return slices.Equal(split(channel), split(name))
}

// forum returns the forum of the server, the one named ForumName, and whether
// it has one.
func (p *Poster) forum(guildID string) (*discordgo.Channel, bool, error) {
	chans, err := p.Discord.GuildChannels(guildID, noRetry)
	if err != nil {
		return nil, false, fmt.Errorf("list the channels: %w", err)
	}

	for _, c := range chans {
		if c.Type == discordgo.ChannelTypeGuildForum && sameName(c.Name, ForumName) {
			return c, true, nil
		}
	}

	return nil, false, nil
}

// forumTags makes sure that the forum has the tags of the posts and returns
// their IDs by name. Creating a tag needs the Manage Channels permission.
// When that fails the poster logs it once, posts with the tags that exist,
// and tries again in an hour.
func (p *Poster) forumTags(forum *discordgo.Channel) map[string]string {
	have := map[string]string{}
	for _, t := range forum.AvailableTags {
		have[strings.ToLower(t.Name)] = t.ID
	}

	byName := func(have map[string]string) map[string]string {
		out := map[string]string{}

		for _, n := range TagNames {
			if id, ok := have[strings.ToLower(n)]; ok {
				out[n] = id
			}
		}

		return out
	}

	var missing []string

	for _, n := range TagNames {
		if _, ok := have[strings.ToLower(n)]; !ok {
			missing = append(missing, n)
		}
	}

	scope := forum.ID + "/tags"
	if len(missing) == 0 || p.paused(scope) {
		return byName(have)
	}

	all := slices.Clone(forum.AvailableTags)
	for _, n := range missing {
		all = append(all, discordgo.ForumTag{Name: n})
	}

	var err error

	if len(all) > maxTags {
		err = fmt.Errorf("the forum has %d tags of %d", len(forum.AvailableTags), maxTags)
	} else {
		var ch *discordgo.Channel

		ch, err = p.Discord.ChannelEditComplex(forum.ID,
			&discordgo.ChannelEdit{AvailableTags: &all}, noRetry)
		if err == nil {
			for _, t := range ch.AvailableTags {
				have[strings.ToLower(t.Name)] = t.ID
			}

			return byName(have)
		}
	}

	if err = p.limited(scope, err); !errors.Is(err, errLimited) {
		if !p.tagWarned[forum.ID] {
			p.Log.Warn("add the tags to the forum: the posts have none until the bot may "+
				"manage channels", "forum", forum.ID, "error", err)

			if p.tagWarned == nil {
				p.tagWarned = map[string]bool{}
			}

			p.tagWarned[forum.ID] = true
		}

		if p.pause == nil {
			p.pause = map[string]time.Time{}
		}

		p.pause[scope] = p.clock().Add(tagRetry)
	}

	return byName(have)
}

// tagIDs returns the IDs of the tags that the forum has.
func tagIDs(tags map[string]string, names []string) []string {
	ids := []string{}

	for _, n := range names {
		if id, ok := tags[n]; ok {
			ids = append(ids, id)
		}
	}

	return ids
}

// The parts of the digest of a post, which each tell whether one thing that
// the bot wrote is up to date.
const (
	partTitle = iota
	partTags
	partBody
	partDiff
	partFollowers
	parts
)

// digestOf splits the digest of a post. A digest of an older layout has no
// valid parts, so that every part is written again.
func digestOf(post store.Post) [parts]string {
	var d [parts]string

	if p := strings.Split(post.Digest, ":"); len(p) == parts {
		copy(d[:], p)
	}

	return d
}

// wantDigest is the digest of what the post should show.
func wantDigest(it Item, ids []string, followers []string, l layout) [parts]string {
	var d [parts]string

	d[partTitle] = hash(Title(it))

	if len(ids) > 0 {
		d[partTags] = hash(strings.Join(ids, ","))
	}

	d[partBody] = bodyPart(it, l)

	if diff := DiffBody(it); diff != "" {
		d[partDiff] = hash(diff)
	}

	d[partFollowers] = hash(strings.Join(followers, "\n"))

	return d
}

func (p *Poster) create(
	ctx context.Context, guildID string, forum *discordgo.Channel, tags map[string]string,
	it Item, followers []string,
) (bool, error) {
	ids := tagIDs(tags, Tags(it))
	files, transient := p.cardFiles(ctx, it)

	th, err := p.Discord.ForumThreadStartComplex(
		forum.ID,
		&discordgo.ThreadStart{
			Name:                Title(it),
			AutoArchiveDuration: archiveAfter,
			AppliedTags:         ids,
		},
		&discordgo.MessageSend{
			Components:      componentsV2(it, files),
			Flags:           discordgo.MessageFlagsIsComponentsV2,
			AllowedMentions: noMentions(),
			Files:           files,
		},
		noRetry,
	)
	if err != nil {
		return false, fmt.Errorf("start a post: %w", err)
	}

	want := wantDigest(it, ids, followers, layoutV2)
	// The diff message and the followers come next.
	want[partDiff], want[partFollowers] = "", ""

	if transient {
		// A card image failed for a reason that may pass: the body part says so,
		// and a later run loads the images again.
		want[partBody] += partialMark

		p.markImages(th.ID)
	}

	post := store.Post{
		RulingID: it.ID, ThreadID: th.ID, Open: true, Revision: it.Revision,
		Format: FormatVersion, Digest: strings.Join(want[:], ":"),
	}

	// Save first: a failure later must not start a second thread.
	if err := p.savePost(ctx, guildID, post); err != nil {
		return true, err
	}

	_, err = p.align(ctx, guildID, tags, post, it, followers, false)

	return true, err
}

// pin pins the first message of a post, so that it is easy to find after a
// long discussion. The ID of the first message of a forum post is the post
// ID. A pin needs the Pin Messages permission: without it the post stays
// unpinned until a later run. It reports whether the pin worked.
func (p *Poster) pin(threadID string) bool {
	if err := p.Discord.ChannelMessagePin(threadID, threadID, noRetry); err != nil {
		p.Log.Warn("pin the first message of a post", "thread", threadID, "error", err)

		return false
	}

	return true
}

// pinDue reports whether a pin of the post may run: at most once in pinRetry
// after a failed pin.
func (p *Poster) pinDue(threadID string) bool {
	t, ok := p.pinTried[threadID]

	return !ok || p.clock().Sub(t) >= pinRetry
}

// imageDue reports whether a post may load its card images again: at most once
// in imageRetry after a failure.
func (p *Poster) imageDue(threadID string) bool {
	t, ok := p.imageTried[threadID]

	return !ok || p.clock().Sub(t) >= imageRetry
}

// markImages keeps the time of a failed image load.
func (p *Poster) markImages(threadID string) {
	if p.imageTried == nil {
		p.imageTried = map[string]time.Time{}
	}

	p.imageTried[threadID] = p.clock()
}

// tryPin pins the first message of a post and keeps the time of a failure.
func (p *Poster) tryPin(threadID string) bool {
	if p.pin(threadID) {
		delete(p.pinTried, threadID)

		return true
	}

	if p.pinTried == nil {
		p.pinTried = map[string]time.Time{}
	}

	p.pinTried[threadID] = p.clock()

	return false
}

// unknownChannel reports whether Discord says that the thread does not exist
// any more: it was deleted.
func unknownChannel(err error) bool {
	var re *discordgo.RESTError

	if !errors.As(err, &re) || re.Response == nil ||
		re.Response.StatusCode != http.StatusNotFound {
		return false
	}

	return re.Message != nil && re.Message.Code == discordgo.ErrCodeUnknownChannel
}

// The Discord error codes of a refusal that retries cannot fix.
const (
	codeMissingAccess      = 50001
	codeMissingPermissions = 50013
	codeThreadArchived     = 50083
	refusalRetry           = time.Hour
)

// errCode is the Discord error code of an error, or 0.
func errCode(err error) int {
	var re *discordgo.RESTError
	if errors.As(err, &re) && re.Message != nil {
		return re.Message.Code
	}

	return 0
}

// forbidden reports a 403 for missing access or permissions.
func forbidden(err error) bool {
	var re *discordgo.RESTError

	return errors.As(err, &re) && re.Response != nil &&
		re.Response.StatusCode == http.StatusForbidden &&
		(errCode(err) == codeMissingAccess || errCode(err) == codeMissingPermissions)
}

// lockedThread reports whether a refusal is about that one thread: the channel
// itself must say that it is locked. A 403 on the whole forum is no such
// refusal, and the code 50083 alone is not either.
func (p *Poster) lockedThread(threadID string, err error) bool {
	if !forbidden(err) && errCode(err) != codeThreadArchived {
		return false
	}

	ch, cerr := p.Discord.Channel(threadID, noRetry)

	return cerr == nil && ch.ThreadMetadata != nil && ch.ThreadMetadata.Locked
}

// holdOff pauses a thread for refusalRetry after a refusal that is not a reason
// to give up on it, like the wait after a failed pin.
func (p *Poster) holdOff(threadID string, err error) {
	if !forbidden(err) && errCode(err) != codeThreadArchived {
		return
	}

	if p.pause == nil {
		p.pause = map[string]time.Time{}
	}

	p.pause[threadID] = p.clock().Add(refusalRetry)

	p.Log.Warn("Discord refuses the bot on a thread: try again in an hour",
		"thread", threadID, "error", err)
}

// gone reports whether Discord answered 404 with the code 10008: the message
// is deleted.
func gone(err error) bool {
	var re *discordgo.RESTError

	return errors.As(err, &re) && re.Response != nil &&
		re.Response.StatusCode == http.StatusNotFound && re.Message != nil &&
		re.Message.Code == discordgo.ErrCodeUnknownMessage
}

// diffMessage sends, edits or deletes the diff message of a post, and returns
// its ID, "" if the post has none.
func (p *Poster) diffMessage(threadID, id, text string) (string, error) {
	switch {
	case text == "" && id == "":
		return "", nil
	case text == "":
		if err := p.Discord.ChannelMessageDelete(threadID, id, noRetry); err != nil && !gone(err) {
			return id, err
		}

		return "", nil
	case id != "":
		_, err := p.Discord.ChannelMessageEditComplex(&discordgo.MessageEdit{
			Channel: threadID, ID: id, Content: &text, AllowedMentions: noMentions(),
		}, noRetry)
		if err == nil || !gone(err) {
			return id, err
		}
	}

	m, err := p.Discord.ChannelMessageSendComplex(threadID,
		&discordgo.MessageSend{Content: text, AllowedMentions: noMentions()}, noRetry)
	if err != nil {
		return "", err
	}

	return m.ID, nil
}

// reviseNote posts the note of a new revision, then deletes the note before
// it. It returns the ID of the new note.
func (p *Poster) reviseNote(guildID, threadID, oldID string, it Item) (string, error) {
	m, err := p.Discord.ChannelMessageSendComplex(threadID, &discordgo.MessageSend{
		Content:         Revised(it, postLink(guildID, threadID)),
		AllowedMentions: noMentions(),
	}, noRetry)
	if err != nil {
		return oldID, err
	}

	// A close note is no revision note: it stays.
	if oldID != "" && !strings.HasPrefix(oldID, closedMark) {
		if err := p.Discord.ChannelMessageDelete(
			threadID,
			oldID,
			noRetry,
		); err != nil &&
			!gone(err) {
			p.Log.Warn("delete the old revision note", "thread", threadID, "error", err)
		}
	}

	return m.ID, nil
}

// botReactions are the reactions that the old bot added to the first message
// of each post.
var botReactions = []string{"✅", "🏁", "❌"}

// retryOn lets discordgo wait for a rate limit and try again. Discord limits the
// reactions and the thread members of a channel to a few for each second, so
// the wait is short, and only these calls ask for it.
var retryOn = discordgo.WithRetryOnRatelimit(true)

// dropBotReactions removes every ✅ 🏁 ❌ reaction, the bot's and the votes
// of people, from the first message of an old post. The emoji votes are gone.
// It is best effort: it needs Manage Messages, a failure is logged once, and
// the post counts as rewritten without it.
func (p *Poster) dropBotReactions(threadID string) {
	for _, e := range botReactions {
		err := p.Discord.MessageReactionsRemoveEmoji(threadID, threadID, e, retryOn)
		if err == nil || p.reactWarned {
			continue
		}

		p.reactWarned = true

		p.Log.Warn("remove the emoji votes from an old post", "thread", threadID, "error", err)
	}
}

// closedOutcome maps the status of a ruling in the answer of an old Codex to
// an outcome.
func closedOutcome(status string) string {
	switch status {
	case "published", "withdrawn", "deleted", "duplicate":
		return status
	}

	return ""
}

// closedMark starts the NoteID of a post whose close note went out, so that
// a retry of the archive does not send it again.
const closedMark = "closed:"

// close ends the post of a ruling that left the waiting rulings: the title
// and the tags show the outcome, a note says it, and the post is archived,
// not locked, so that people can still reply. archived says that the post
// is archived already: the first edit opens it.
func (p *Poster) close(
	ctx context.Context, guildID string, tags map[string]string, post store.Post, ans answer,
	archived bool,
) error {
	th := post.ThreadID
	e, has := ans.Ended[post.RulingID]
	outcome := closedOutcome(ans.Closed[post.RulingID])
	complete := false

	if has {
		outcome = e.Outcome

		res, err := p.alignWith(ctx, guildID, tags, post, e, ans.Followers, archived, false)
		if err != nil {
			return err
		}

		post, complete = res.Post, res.Complete
	} else if archived {
		no := false
		if _, err := p.Discord.ChannelEditComplex(th,
			&discordgo.ChannelEdit{Archived: &no, Locked: &no}, noRetry); err != nil {
			return fmt.Errorf("open the post to close it: %w", p.limited(th, err))
		}
	}

	// A note before the archive: an archived post takes no message. A retry
	// of the archive sends it only once.
	if !strings.HasPrefix(post.NoteID, closedMark) {
		m, err := p.Discord.ChannelMessageSendComplex(th, &discordgo.MessageSend{
			Content: CloseNote(outcome), AllowedMentions: noMentions(),
		}, noRetry)
		if err != nil {
			return fmt.Errorf("note the close: %w", p.limited(th, err))
		}

		post.NoteID = closedMark + m.ID
		if err := p.savePost(ctx, guildID, post); err != nil {
			return err
		}
	}

	yes := true
	if _, err := p.Discord.ChannelEditComplex(th,
		&discordgo.ChannelEdit{Archived: &yes}, noRetry); err != nil {
		return fmt.Errorf("close the post: %w", p.limited(th, err))
	}

	post.Open = false
	if has && !complete {
		// A rename waits: the post counts as old, so that a later run rewrites it.
		post.Format = min(post.Format, FormatVersion-1)
	}

	return p.savePost(ctx, guildID, post)
}

// migrateClosed rewrites a closed post of an old layout from the ended ruling
// that Codex sent. It returns the post as it is now.
func (p *Poster) migrateClosed(
	ctx context.Context, guildID string, tags map[string]string, post store.Post, ans answer,
) (alignResult, error) {
	e, ok := ans.Ended[post.RulingID]
	if !ok {
		// Codex does not know the ruling: nothing to rewrite, and no reason to
		// ask again.
		p.Log.Warn("a closed post has no ended ruling in Codex", "thread", post.ThreadID,
			"ruling", post.RulingID)

		post.Format = FormatFinal

		return alignResult{Post: post}, p.savePost(ctx, guildID, post)
	}

	return p.align(ctx, guildID, tags, post, e, ans.Followers, true)
}

// deferBody keeps a V2 edit back while the card images do not load: the edit
// would drop the images that the message has. The edit waits for the hourly
// image retry, and goes out after one hour at the latest. It reports whether
// the edit waits.
func (p *Poster) deferBody(threadID string) bool {
	t, ok := p.deferredAt[threadID]
	if ok && p.clock().Sub(t) >= imageRetry {
		delete(p.deferredAt, threadID)

		return false
	}

	if !ok {
		if p.deferredAt == nil {
			p.deferredAt = map[string]time.Time{}
		}

		p.deferredAt[threadID] = p.clock()
	}

	p.markImages(threadID)

	return true
}

// bodyWaits reports a V2 edit that waits for the next image retry.
func (p *Poster) bodyWaits(threadID string) bool {
	_, ok := p.deferredAt[threadID]

	return ok && !p.imageDue(threadID)
}

// SourceLink is one source of a ruling: its text and its web address.
type SourceLink struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

// noteForum logs the forum of a server once: at info when it is found, and at
// warn when an enabled server has none. A later run logs again only after the
// forum changed or came back.
func (p *Poster) noteForum(guildID string, forum *discordgo.Channel, found bool) {
	if p.forumSeen == nil {
		p.forumSeen, p.noForum = map[string]string{}, map[string]bool{}
	}

	if !found {
		delete(p.forumSeen, guildID)

		if !p.noForum[guildID] {
			p.noForum[guildID] = true

			p.Log.Warn("the server has no forum for the posts: make a forum named "+ForumName,
				"guild", guildID)
		}

		return
	}

	delete(p.noForum, guildID)

	if p.forumSeen[guildID] != forum.ID {
		p.forumSeen[guildID] = forum.ID

		p.Log.Info("the forum of the posts", "guild", guildID, "forum", forum.Name, "id", forum.ID)
	}
}
