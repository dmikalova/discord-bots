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
}

// AssessmentGuilds returns the servers where the bot posts the assessments.
func (s *Store) AssessmentGuilds(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(
		ctx,
		`SELECT guild_id FROM discord_bots.assessment_guilds ORDER BY guild_id`,
	)
	if err != nil {
		return nil, fmt.Errorf("read the assessment servers: %w", err)
	}

	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the assessment servers: %w", err)
	}

	return out, nil
}

// Assessments reports whether the bot posts the assessments in a server.
func (s *Store) Assessments(ctx context.Context, guildID string) (bool, error) {
	var on bool

	err := s.db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM discord_bots.assessment_guilds WHERE guild_id = $1)`,
		guildID).Scan(&on)
	if err != nil {
		return false, fmt.Errorf("read the assessment server: %w", err)
	}

	return on, nil
}

// SetAssessments turns the assessments of a server on or off.
func (s *Store) SetAssessments(ctx context.Context, guildID string, on bool, by string) error {
	var err error

	if on {
		_, err = s.db.Exec(ctx,
			`INSERT INTO discord_bots.assessment_guilds (guild_id, enabled_by) VALUES ($1, $2)
			 ON CONFLICT (guild_id) DO NOTHING`, guildID, by)
	} else {
		_, err = s.db.Exec(ctx,
			`DELETE FROM discord_bots.assessment_guilds WHERE guild_id = $1`, guildID)
	}

	if err != nil {
		return fmt.Errorf("write the assessment server: %w", err)
	}

	return nil
}

// Posts returns the forum posts of a server by ruling ID.
func (s *Store) Posts(ctx context.Context, guildID string) (map[string]Post, error) {
	rows, err := s.db.Query(ctx,
		`SELECT ruling_id, thread_id, open FROM discord_bots.assessment_posts WHERE guild_id = $1`,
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
		`INSERT INTO discord_bots.assessment_posts (guild_id, ruling_id, thread_id, open)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (guild_id, ruling_id) DO UPDATE
		 SET thread_id = EXCLUDED.thread_id, open = EXCLUDED.open, updated_at = now()`,
		guildID, p.RulingID, p.ThreadID, p.Open)
	if err != nil {
		return fmt.Errorf("write the assessment post: %w", err)
	}

	return nil
}
