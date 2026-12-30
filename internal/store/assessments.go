package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Post is the forum post of one ruling in one server: the newest thread of
// the ruling.
type Post struct {
	RulingID string
	ThreadID string
	Open     bool
	// Revision is the ruling revision that the post shows.
	Revision int
	// Digest is the hash of each part of the post that the bot wrote.
	Digest string
	// Pinned is true once the first message of the post is pinned.
	Pinned bool
	// Format is the version of the post layout. 0 is a post from before the
	// versions. The bot rewrites each post below the current version.
	Format int
	// DiffID is the ID of the message with the changes from the published
	// text, or "" if the post has none.
	DiffID string
	// NoteID is the ID of the last revision note of the post, or "".
	NoteID string
}

// Posts returns the forum posts of a server by ruling ID.
func (s *Store) Posts(ctx context.Context, guildID string) (map[string]Post, error) {
	rows, err := s.db.Query(ctx,
		`SELECT ruling_id, thread_id, open, revision, digest, pinned, format, diff_id, note_id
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

// SavePost writes the forum post of a ruling in a server. A ruling that waits
// again after its post closed gets a new thread, which replaces the row.
func (s *Store) SavePost(ctx context.Context, guildID string, p Post) error {
	_, err := s.db.Exec(ctx,
		`INSERT INTO discord_bots.assessment_posts
		 (guild_id, ruling_id, thread_id, open, revision, digest, pinned, format, diff_id, note_id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT (guild_id, ruling_id) DO UPDATE
		 SET thread_id = EXCLUDED.thread_id, open = EXCLUDED.open,
		     revision = EXCLUDED.revision, digest = EXCLUDED.digest, pinned = EXCLUDED.pinned,
		     format = EXCLUDED.format, diff_id = EXCLUDED.diff_id, note_id = EXCLUDED.note_id,
		     updated_at = now()`,
		guildID, p.RulingID, p.ThreadID, p.Open, p.Revision, p.Digest, p.Pinned, p.Format,
		p.DiffID, p.NoteID)
	if err != nil {
		return fmt.Errorf("write the assessment post: %w", err)
	}

	return nil
}
