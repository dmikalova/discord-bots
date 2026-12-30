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
		if post := posts[id]; !post.Open {
			s.closedPost(ctx, post)
		}
	}

	s.start(ctx)

	return errors.Join(s.errs...)
}

// deleted records a thread that Discord does not know any more: someone
// deleted it. The post is closed and needs no rewrite, so that its place is
// free.
func (s *sweep) deleted(ctx context.Context, post store.Post) {
	s.p.Log.Warn("a post was deleted in Discord", "thread", post.ThreadID, "ruling", post.RulingID)

	post.Open, post.Format = false, FormatVersion

	s.fail(s.p.savePost(ctx, s.guildID, post))
}

// openPost closes the post of a ruling that ended, and brings the post of a
// waiting ruling in step with it. A post counts toward the open posts unless
// it closed or its thread is gone, and toward the rewrites when a call worked
// or Discord limited the rate.
func (s *sweep) openPost(ctx context.Context, post store.Post, active map[string]bool) {
	it, waits := s.waiting[post.RulingID]
	th := post.ThreadID

	if s.p.paused(th) || waits && post.Format < FormatVersion && s.migrated >= MigrateBatch {
		s.open++

		return
	}

	var (
		out store.Post
		err error
	)

	if waits {
		if err = s.p.wake(th, active); err == nil {
			out, _, err = s.p.align(ctx, s.guildID, s.tags, post, it, s.ans.Followers, false)
		}
	} else {
		err = s.p.close(ctx, s.guildID, s.tags, post, s.ans, active != nil && !active[th])
	}

	err = s.p.limited(th, err)

	switch {
	case unknownChannel(err):
		s.deleted(ctx, post)
	case err == nil:
		if waits {
			s.open++

			if post.Format < FormatVersion && out != post {
				s.migrated++
			}
		}
	case errors.Is(err, errLimited):
		s.open++

		if waits && post.Format < FormatVersion {
			s.migrated++
		}
	default:
		s.open++
		s.fail(err)
	}
}

// closedPost rewrites a closed post of an old layout, up to MigrateBatch
// posts in a run. Codex sends the ruling of each post that the request asked
// for.
func (s *sweep) closedPost(ctx context.Context, post store.Post) {
	if post.Format >= FormatVersion || s.migrated >= MigrateBatch || !s.p.asked[post.RulingID] ||
		s.p.paused(post.ThreadID) {
		return
	}

	if _, waits := s.waiting[post.RulingID]; waits {
		return
	}

	out, err := s.p.migrateClosed(ctx, s.guildID, s.tags, post, s.ans)
	s.afterRewrite(ctx, post, out, err)
}

// afterRewrite counts a rewrite of a closed post toward the batch and keeps
// its error. It reports whether the post is in the new layout or gone.
func (s *sweep) afterRewrite(ctx context.Context, post, out store.Post, err error) bool {
	err = s.p.limited(post.ThreadID, err)

	switch {
	case unknownChannel(err):
		s.deleted(ctx, post)

		return true
	case err == nil:
		if out != post {
			s.migrated++
		}

		return out.Format >= FormatVersion
	case errors.Is(err, errLimited):
		s.migrated++
	default:
		s.fail(err)
	}

	return false
}

// start starts the posts of the first waiting rulings that have none, while
// fewer than MaxOpen posts are open. A ruling whose post closed gets a new
// thread. The new thread replaces the closed post, so an old closed post is
// rewritten first.
func (s *sweep) start(ctx context.Context) {
	for _, it := range s.ans.Items {
		if s.open >= MaxOpen || s.p.paused(s.forum.ID) {
			return
		}

		post, ok := s.posts[it.ID]
		if ok && post.Open {
			continue
		}

		if ok && !s.retire(ctx, post, it) {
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

// retire rewrites an old closed post of a ruling that waits again, before its
// new thread replaces it. It reports whether the new thread may start now.
func (s *sweep) retire(ctx context.Context, post store.Post, it Item) bool {
	if post.Format >= FormatVersion {
		return true
	}

	if s.migrated >= MigrateBatch || s.p.paused(post.ThreadID) {
		return false
	}

	out, err := s.p.rewriteClosed(ctx, s.guildID, s.tags, post, it, s.ans.Followers)

	return s.afterRewrite(ctx, post, out, err)
}
