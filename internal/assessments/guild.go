package assessments

import (
	"context"
	"errors"
	"maps"
	"slices"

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

	post.Open, post.Format = false, FormatVersion

	s.fail(s.p.savePost(ctx, s.guildID, post))

	s.posts[post.RulingID] = post
}

// dropped reports whether the error ends the post, and gives up on it. A
// refusal ends a post in the old layout, and a post that closes.
func (s *sweep) dropped(ctx context.Context, post store.Post, closing bool, err error) bool {
	switch {
	case unknownChannel(err):
		s.drop(ctx, post, "the thread was deleted", err)
	case forbidden(err) && (closing || post.Format < FormatVersion):
		s.drop(ctx, post, "Discord refuses the bot on the thread", err)
	default:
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
	old := waits && post.Format < FormatVersion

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
			res, err = s.p.align(ctx, s.guildID, s.tags, post, it, s.ans.Followers, false)
		}
	} else {
		err = s.p.close(ctx, s.guildID, s.tags, post, s.ans, active != nil && !active[th])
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
	if post.Format >= FormatVersion || s.migrated >= MigrateBatch || s.p.paused(post.ThreadID) {
		return
	}

	if it, waits := s.waiting[post.RulingID]; waits {
		s.reopen(ctx, post, it)

		return
	}

	if !s.p.asked[post.RulingID] {
		return
	}

	res, err := s.p.migrateClosed(ctx, s.guildID, s.tags, post, s.ans)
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

	res, err := s.p.alignWith(ctx, s.guildID, s.tags, post, it, s.ans.Followers, true, false)
	if !s.afterRewrite(ctx, post, res, err) {
		return
	}

	out := res.Post
	out.Open = true

	if err := s.p.savePost(ctx, s.guildID, out); err != nil {
		s.fail(err)

		return
	}

	s.posts[out.RulingID] = out
	s.open++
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

	if res.Touched || errors.Is(err, errLimited) {
		s.migrated++
	}

	s.fail(err)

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

		if post, ok := s.posts[it.ID]; ok && (post.Open || post.Format < FormatVersion) {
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
