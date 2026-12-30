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

// openPost closes the post of a ruling that ended, and brings the post of a
// waiting ruling in step with it.
func (s *sweep) openPost(ctx context.Context, post store.Post, active map[string]bool) {
	it, waits := s.waiting[post.RulingID]

	switch {
	case s.p.paused(post.ThreadID):
		s.open++

		return
	case waits && post.Format < FormatVersion && s.migrated >= MigrateBatch:
		s.open++

		return
	case !waits:
		err := s.p.close(ctx, s.guildID, s.tags, post, s.ans)
		if err != nil {
			s.open++
		}

		s.fail(s.p.limited(post.ThreadID, err))

		return
	}

	s.open++

	if post.Format < FormatVersion {
		s.migrated++
	}

	err := s.p.wake(post.ThreadID, active)
	if err == nil {
		_, _, err = s.p.align(ctx, s.guildID, s.tags, post, it, s.ans.Followers, false)
	}

	s.fail(s.p.limited(post.ThreadID, err))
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

	s.migrated++

	err := s.p.migrateClosed(ctx, s.guildID, s.tags, post, s.ans)
	s.fail(s.p.limited(post.ThreadID, err))
}

// start starts the posts of the first waiting rulings that have none, while
// fewer than MaxOpen posts are open. A ruling whose post closed gets a new
// thread.
func (s *sweep) start(ctx context.Context) {
	for _, it := range s.ans.Items {
		if s.open >= MaxOpen || s.p.paused(s.forum.ID) {
			return
		}

		if post, ok := s.posts[it.ID]; ok && post.Open {
			continue
		}

		err := s.p.create(ctx, s.guildID, s.forum, s.tags, it, s.ans.Followers)
		if err != nil {
			s.fail(s.p.limited(s.forum.ID, err))

			continue
		}

		s.open++
	}
}
