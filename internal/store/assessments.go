package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Post is the forum post of one ruling in one server.
type Post struct {
	RulingID string
	ThreadID string
	Open     bool
	// Revision is the ruling revision that the post shows.
	Revision int
	// Digest is the hash of the title and the first message of the post.
	Digest string
	// Pinned is true once the first message of the post is pinned.
	Pinned bool
}

// Posts returns the forum posts of a server by ruling ID.
func (s *Store) Posts(ctx context.Context, guildID string) (map[string]Post, error) {
	rows, err := s.db.Query(ctx,
		`SELECT ruling_id, thread_id, open, revision, digest, pinned
		 FROM discord_bots.assessment_posts WHERE guild_id = $1`,
		guildID)
	if err != nil {
		return nil, fmt.Errorf("read the assessment posts: %w", err)
	}

	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Post])
	if err != nil {
		return nil, fmt.Errorf("read the assessment posts: %w", err)
	}

	out := make(map[string]Post, len(list))
	for _, p := range list {
		out[p.RulingID] = p
	}

	return out, nil
}

// SavePost writes the forum post of a ruling in a server.
func (s *Store) SavePost(ctx context.Context, guildID string, p Post) error {
	_, err := s.db.Exec(ctx,
		`INSERT INTO discord_bots.assessment_posts
		 (guild_id, ruling_id, thread_id, open, revision, digest, pinned)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (guild_id, ruling_id) DO UPDATE
		 SET thread_id = EXCLUDED.thread_id, open = EXCLUDED.open,
		     revision = EXCLUDED.revision, digest = EXCLUDED.digest, pinned = EXCLUDED.pinned,
		     updated_at = now()`,
		guildID, p.RulingID, p.ThreadID, p.Open, p.Revision, p.Digest, p.Pinned)
	if err != nil {
		return fmt.Errorf("write the assessment post: %w", err)
	}

	return nil
}
