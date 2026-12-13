// Package store keeps the settings of each Discord server in Postgres.
package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Settings are the choices of one Discord server.
type Settings struct {
	// Brackets turns on the [card name] lookup in messages.
	Brackets bool
	// Language is the default language of the card images.
	Language string
}

// Default are the settings of a server that has changed nothing.
var Default = Settings{Brackets: true, Language: "en"}

// cacheTTL bounds how long a change on one process takes to reach the
// other. The service writes the settings and the Gateway reads them.
const cacheTTL = time.Minute

type cached struct {
	s  Settings
	at time.Time
}

// Store reads and writes the settings.
type Store struct {
	db *pgxpool.Pool

	mu    sync.Mutex
	cache map[string]cached
}

// Open connects to Postgres. The transaction pooler does not keep prepared
// statements, so the pool uses the simple protocol.
func Open(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("parse the database URL")
	}

	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cfg.MaxConns = 4

	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to the database: %w", err)
	}

	return &Store{db: db, cache: map[string]cached{}}, nil
}

// Close closes the pool.
func (s *Store) Close() {
	s.db.Close()
}

// Get returns the settings of a server, or Default if it has none.
func (s *Store) Get(ctx context.Context, guildID string) (Settings, error) {
	s.mu.Lock()
	if c, ok := s.cache[guildID]; ok && time.Since(c.at) < cacheTTL {
		s.mu.Unlock()
		return c.s, nil
	}
	s.mu.Unlock()

	out := Default

	err := s.db.QueryRow(ctx,
		`SELECT brackets, language FROM discord_bots.guild_settings WHERE guild_id = $1`,
		guildID,
	).Scan(&out.Brackets, &out.Language)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Default, fmt.Errorf("read the settings: %w", err)
	}

	s.remember(guildID, out)

	return out, nil
}

// Put writes the settings of a server.
func (s *Store) Put(ctx context.Context, guildID string, v Settings) error {
	_, err := s.db.Exec(ctx,
		`INSERT INTO discord_bots.guild_settings (guild_id, brackets, language, updated_at)
		 VALUES ($1, $2, $3, now())
		 ON CONFLICT (guild_id) DO UPDATE
		 SET brackets = EXCLUDED.brackets, language = EXCLUDED.language, updated_at = now()`,
		guildID, v.Brackets, v.Language,
	)
	if err != nil {
		return fmt.Errorf("write the settings: %w", err)
	}

	s.remember(guildID, v)

	return nil
}

func (s *Store) remember(guildID string, v Settings) {
	s.mu.Lock()
	s.cache[guildID] = cached{s: v, at: time.Now()}
	s.mu.Unlock()
}
