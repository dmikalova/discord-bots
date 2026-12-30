package assessments

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

// sweep is the work of one run in one server.
type sweep struct {
	p       *Poster
	guildID string
	forum   *discordgo.Channel
	tags    map[string]string
	ans     answer
	posts   map[string]store.Post
	waiting map[string]Item
	// open counts the open posts, migrated the old posts that this run
	// rewrote.
	open, migrated int
	errs           []error
}

// fail keeps an error of one post. A rate limit is no failure: the poster
// paused the thread and a later run retries.
func (s *sweep) fail(err error) {
	if err != nil && !errors.Is(err, errLimited) {
		s.errs = append(s.errs, err)
	}
}

// guild closes the posts of the rulings that ended, rewrites the old posts,
// and starts posts for the first waiting rulings up to MaxOpen.
func (p *Poster) guild(ctx context.Context, guildID string, ans answer) error {
	forum, found, err := p.forum(guildID)
	if err != nil {
		return err
	}

	if p.ready == nil {
		p.ready = map[string]bool{}
	}

	p.noteForum(guildID, forum, found)
	p.ready[guildID] = found
	if !found {
		return nil
	}

	posts, err := p.postsOf(ctx, guildID)
	if err != nil {
		return err
	}

	s := &sweep{
		p: p, guildID: guildID, forum: forum, tags: p.forumTags(forum), ans: ans, posts: posts,
		waiting: make(map[string]Item, len(ans.Items)),
	}

	for _, it := range ans.Items {
		s.waiting[it.ID] = it
	}

	active := p.active(guildID)
	if active == nil {
		// Without the list of active threads no post is edited, closed or
		// started in this run.
		return nil
	}

	// The open posts first, then the closed posts to rewrite, then the new
	// posts.
	for _, id := range slices.Sorted(maps.Keys(posts)) {
		if post := posts[id]; post.Open {
			s.openPost(ctx, post, active)
		}
	}

	for _, id := range slices.Sorted(maps.Keys(posts)) {
		if post := s.posts[id]; !post.Open {
			s.closedPost(ctx, post)
		}
	}

	s.start(ctx)

	return errors.Join(s.errs...)
}

// drop gives up on a post: its thread is gone, or Discord refuses the bot on
// it for good (a thread that a moderator locked). The post is closed and
// counts as rewritten, so that it holds no place and no batch, and a ruling
// that waits gets a new thread.
func (s *sweep) drop(ctx context.Context, post store.Post, why string, err error) {
	s.p.Log.Warn("give up on a post: "+why, "thread", post.ThreadID, "ruling", post.RulingID,
		"error", err)

	post.Open, post.Format = false, FormatFinal

	s.save(ctx, post)
}

// lock keeps a post whose thread a moderator locked below FormatVersion, with
// the time in its NoteID: it holds no place and blocks no ruling, and a later
// run tries it again as a closed post once lockedRetry is over.
func (s *sweep) lock(ctx context.Context, post store.Post, err error) {
	s.p.Log.Warn("give up on a post for now: the thread is locked", "thread", post.ThreadID,
		"ruling", post.RulingID, "error", err)

	post.Open, post.Format = false, min(post.Format, FormatVersion-1)
	post.NoteID = lockedMark + strconv.FormatInt(s.p.clock().Unix(), 10)

	s.save(ctx, post)
}

func (s *sweep) save(ctx context.Context, post store.Post) {
	s.fail(s.p.savePost(ctx, s.guildID, post))

	s.posts[post.RulingID] = post
}

// dropped reports whether the error ends the post, and gives up on it. A
// refusal ends a post in the old layout, and a post that closes, when it is
// about that one thread: it is locked. Any other refusal, such as a 403 on the
// whole forum, pauses the thread for an hour and goes on as an error.
func (s *sweep) dropped(ctx context.Context, post store.Post, closing bool, err error) bool {
	switch {
	case unknownChannel(err):
		s.drop(ctx, post, "the thread was deleted", err)
	case (closing || needsRewrite(post)) && s.p.lockedThread(post.ThreadID, err):
		if needsRewrite(post) {
			// An old post: the bot tries it again once a day.
			s.lock(ctx, post, err)
		} else {
			// A post in the new layout that a moderator locked: leave it as it is.
			s.drop(ctx, post, "the thread is locked", err)
		}
	default:
		s.p.holdOff(post.ThreadID, err)

		return false
	}

	return true
}

// openPost closes the post of a ruling that ended, and brings the post of a
// waiting ruling in step with it. A post counts toward the open posts unless
// it closed or was given up, and toward the rewrites when it made a call.
func (s *sweep) openPost(ctx context.Context, post store.Post, active map[string]bool) {
	it, waits := s.waiting[post.RulingID]
	th := post.ThreadID
	old := waits && needsRewrite(post)

	if s.p.paused(th) || old && s.migrated >= MigrateBatch {
		s.open++

		return
	}

	var (
		res alignResult
		err error
	)

	if waits {
		if err = s.p.wake(th, active); err == nil {
			res, err = s.p.align(ctx, s.guildID, s.tagsOf(post), post, it, s.ans.Followers, false)
		}
	} else {
		err = s.p.close(ctx, s.guildID, s.tagsOf(post), post, s.ans, active != nil && !active[th])
	}

	err = s.p.limited(th, err)

	if s.dropped(ctx, post, !waits, err) {
		return
	}

	// A closed post is no open post. Any other post still holds its place.
	if waits || err != nil {
		s.open++
	}

	if old && (res.Touched || errors.Is(err, errLimited)) {
		s.migrated++
	}

	s.fail(err)
}

// closedPost brings back or rewrites a closed post of an old layout, up to
// MigrateBatch posts in a run. The old bot closed a post when a reviewer asked
// for changes, so an old closed post of a ruling that waits again is the open
// post of that ruling: it opens in place. Codex sends the ruling of each other
// post that the request asked for.
func (s *sweep) closedPost(ctx context.Context, post store.Post) {
	if !needsRewrite(post) {
		return
	}

	full := s.migrated >= MigrateBatch || s.p.paused(post.ThreadID)

	// A waiting ruling first: when its post cannot open this run, start decides.
	if it, waits := s.waiting[post.RulingID]; waits {
		if reopenable(post) && !full {
			s.reopen(ctx, post, it)
		}

		return
	}

	if full {
		return
	}

	if !s.p.asked[post.RulingID] || s.p.lockedRecently(post) {
		return
	}

	res, err := s.p.migrateClosed(ctx, s.guildID, s.tagsOf(post), post, s.ans)
	s.afterRewrite(ctx, post, res, err)
}

// reopen opens an old closed post in place as the open post of its ruling:
// open, unlocked, with the new title, message, tags and no emoji votes. It
// keeps the thread and the row, and starts no new thread.
func (s *sweep) reopen(ctx context.Context, post store.Post, it Item) {
	// An old post waits for its rename, and for a free place.
	if s.open >= MaxOpen || !s.p.canRename(post.ThreadID) {
		return
	}

	res, err := s.p.alignWith(
		ctx,
		s.guildID,
		s.tagsOf(post),
		post,
		it,
		s.ans.Followers,
		true,
		false,
	)
	err = s.p.limited(post.ThreadID, err)

	if s.dropped(ctx, post, false, err) {
		return
	}

	s.count(res, err)

	// Once the thread is open the post is open, whatever failed after it: the
	// edits of an open post finish the rest.
	if res.Post.Open {
		s.posts[post.RulingID] = res.Post
		s.open++
	}
}

// reopenable reports whether the old bot closed a post, which the new bot
// never closes without its close note.
func reopenable(post store.Post) bool {
	return needsRewrite(post) && !strings.HasPrefix(post.NoteID, closedMark) &&
		!strings.HasPrefix(post.NoteID, lockedMark)
}

// holdsRuling reports whether a closed post keeps its ruling from getting a new
// thread: the old bot closed it, and it opens again in place. A post of
// FormatVersion that only matches the heuristic of the first version (no title
// in its digest) holds nothing: if it did not open this run, the ruling gets a
// new thread.
func holdsRuling(post store.Post) bool {
	return reopenable(post) && post.Format < FormatVersion
}

// count counts a rewrite toward the batch when it made a call, and keeps its
// error.
func (s *sweep) count(res alignResult, err error) {
	if res.Touched || errors.Is(err, errLimited) {
		s.migrated++
	}

	s.fail(err)
}

// afterRewrite counts a rewrite of a closed post toward the batch when it made
// a call, and keeps its error. It reports whether the post is in the new
// layout in full.
func (s *sweep) afterRewrite(
	ctx context.Context,
	post store.Post,
	res alignResult,
	err error,
) bool {
	err = s.p.limited(post.ThreadID, err)

	if s.dropped(ctx, post, false, err) {
		return false
	}

	s.count(res, err)

	return err == nil && res.Post.Format >= FormatVersion
}

// start starts the posts of the first waiting rulings that have none, while
// fewer than MaxOpen posts are open. A ruling whose post closed in the new
// layout gets a new thread. An old closed post is its ruling's post: it opens
// again in place, and no thread starts for it.
func (s *sweep) start(ctx context.Context) {
	for _, it := range s.ans.Items {
		if s.open >= MaxOpen || s.p.paused(s.forum.ID) {
			return
		}

		if post, ok := s.posts[it.ID]; ok && (post.Open || holdsRuling(post)) {
			continue
		}

		created, err := s.p.create(ctx, s.guildID, s.forum, s.tags, it, s.ans.Followers)
		if created {
			// The thread exists, whatever failed after it.
			s.open++
		}

		if err != nil {
			s.fail(s.p.limited(s.forum.ID, err))
		}
	}
}

// tagsOf is the tags for a post: the tag IDs belong to one forum, and Discord
// answers 400 to a tag of another forum. A thread that the active list showed
// under another parent gets none, and the tag part of its digest stays as it is.
func (s *sweep) tagsOf(post store.Post) map[string]string {
	if parent, ok := s.p.parents[post.ThreadID]; ok && parent != "" && parent != s.forum.ID {
		return nil
	}

	return s.tags
}
