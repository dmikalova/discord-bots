// Package cards reads the keyforge-data card dataset from the public bucket
// and finds cards by name. It reads the dataset again when it changes, so a
// new set needs no deploy.
package cards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dmikalova/keyforge-data/card"
	"github.com/dmikalova/keyforge-data/query"
)

// Bucket is the public bucket of the card dataset.
const Bucket = "https://storage.googleapis.com/mklv-keyforge-cards-public/"

// GalleryURL is the base of the card pages of the gallery.
const GalleryURL = "https://gallery.keyforge.cards/card/"

// DefaultInterval is the time between two checks of the dataset.
const DefaultInterval = 5 * time.Minute

// The largest files that the loader reads.
const (
	maxPointer = 64 << 10
	maxDataset = 256 << 20
)

// English is the language of the dataset itself.
const English = "en"

// Snapshot is one loaded dataset with its index of names.
type Snapshot struct {
	Version string
	Houses  map[string]string
	cards   []*card.Card
	byName  map[string]*card.Card
	byID    map[string]*card.Card
}

// NewSnapshot indexes a dataset by folded title and alias.
func NewSnapshot(ds *card.Dataset) *Snapshot {
	s := &Snapshot{
		Version: ds.Version,
		Houses:  ds.Labels["houses"],
		cards:   make([]*card.Card, 0, len(ds.Cards)),
		byName:  make(map[string]*card.Card, len(ds.Cards)*2),
		byID:    make(map[string]*card.Card, len(ds.Cards)),
	}

	for i := range ds.Cards {
		c := &ds.Cards[i]
		s.cards = append(s.cards, c)
		s.byID[c.ID] = c

		// An evil twin shares its folded title with the original. The
		// original keeps the bare name.
		if _, taken := s.byName[c.Folded]; !taken {
			s.byName[c.Folded] = c
		}

		for _, a := range c.Aliases {
			if _, taken := s.byName[a]; !taken {
				s.byName[a] = c
			}
		}
	}

	return s
}

// HouseName returns the name of a house slug, or the slug.
func (s *Snapshot) HouseName(slug string) string {
	if h := s.Houses[slug]; h != "" {
		return h
	}

	return slug
}

// ByID returns the card with a dataset ID.
func (s *Snapshot) ByID(id string) (*card.Card, bool) {
	if s == nil {
		return nil, false
	}

	c, ok := s.byID[id]

	return c, ok
}

// Title returns the title of the card with a dataset ID, or "".
func (s *Snapshot) Title(id string) string {
	if c, ok := s.ByID(id); ok {
		return c.Title
	}

	return ""
}

// Find returns the card that name means: an exact title or alias first,
// then the shortest title that starts with the name, then the shortest
// title that contains it.
func (s *Snapshot) Find(name string) (*card.Card, bool) {
	if s == nil {
		return nil, false
	}

	q := query.Fold(name)
	if q == "" {
		return nil, false
	}

	if c, ok := s.byName[q]; ok {
		return c, true
	}

	if m := s.Search(name, 1); len(m) > 0 {
		return m[0], true
	}

	return nil, false
}

// Search returns at most limit cards whose title starts with or contains
// the name, prefix matches first and shorter titles first.
func (s *Snapshot) Search(name string, limit int) []*card.Card {
	if s == nil || limit <= 0 {
		return nil
	}

	q := query.Fold(name)

	type hit struct {
		c      *card.Card
		prefix bool
	}

	var hits []hit

	for _, c := range s.cards {
		switch {
		case q == "" || strings.HasPrefix(c.Folded, q):
			hits = append(hits, hit{c, true})
		case strings.Contains(c.Folded, q):
			hits = append(hits, hit{c, false})
		}
	}

	slices.SortStableFunc(hits, func(a, b hit) int {
		if a.prefix != b.prefix {
			if a.prefix {
				return -1
			}

			return 1
		}

		if d := len(a.c.Folded) - len(b.c.Folded); d != 0 {
			return d
		}

		return strings.Compare(a.c.Folded, b.c.Folded)
	})

	out := make([]*card.Card, 0, min(limit, len(hits)))
	for _, h := range hits[:min(limit, len(hits))] {
		out = append(out, h.c)
	}

	return out
}

// Loader keeps the current snapshot and the language files.
type Loader struct {
	Base     string
	HTTP     *http.Client
	Log      *slog.Logger
	Interval time.Duration

	current atomic.Pointer[Snapshot]
	mu      sync.Mutex

	localesMu sync.Mutex
	locales   map[string]*card.Localized
	entries   map[string]card.LocaleEntry
}

// NewLoader returns a loader that reads from the public bucket.
func NewLoader(log *slog.Logger) *Loader {
	if log == nil {
		log = slog.Default()
	}

	return &Loader{
		Base:     Bucket,
		HTTP:     &http.Client{Timeout: time.Minute},
		Log:      log,
		Interval: DefaultInterval,
		locales:  map[string]*card.Localized{},
		entries:  map[string]card.LocaleEntry{},
	}
}

// Current returns the loaded snapshot, or nil before the first load.
func (l *Loader) Current() *Snapshot {
	return l.current.Load()
}

// Refresh loads the dataset if the pointer names a new version, and the
// list of languages.
func (l *Loader) Refresh(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	var latest card.Latest
	if err := l.getJSON(ctx, l.Base+card.LatestPath, maxPointer, &latest); err != nil {
		return fmt.Errorf("the dataset pointer: %w", err)
	}

	if latest.Version == "" || latest.URL == "" {
		return errors.New("cards: the dataset pointer has no version")
	}

	if cur := l.current.Load(); cur == nil || cur.Version != latest.Version {
		var ds card.Dataset
		if err := l.getJSON(ctx, latest.URL, maxDataset, &ds); err != nil {
			return fmt.Errorf("the dataset %s: %w", latest.Version, err)
		}

		l.current.Store(NewSnapshot(&ds))
		l.Log.Info("dataset loaded", "version", ds.Version, "cards", len(ds.Cards))
	}

	var entries map[string]card.LocaleEntry
	if err := l.getJSON(ctx, l.Base+card.LocalesPath, maxPointer, &entries); err != nil {
		return fmt.Errorf("the language list: %w", err)
	}

	l.localesMu.Lock()
	for code, e := range entries {
		if old, ok := l.entries[code]; ok && old.Version != e.Version {
			delete(l.locales, code)
		}
	}
	l.entries = entries
	l.localesMu.Unlock()

	return nil
}

// Languages returns the published language codes, sorted, with English.
func (l *Loader) Languages() []string {
	l.localesMu.Lock()
	defer l.localesMu.Unlock()

	out := []string{English}
	for code := range l.entries {
		out = append(out, code)
	}

	slices.Sort(out[1:])

	return out
}

// Localized returns the translations of a language. English and an
// unknown language give nil, which the card package treats as English. A
// language file loads on first use.
func (l *Loader) Localized(ctx context.Context, code string) *card.Localized {
	if code == "" || code == English {
		return nil
	}

	l.localesMu.Lock()
	defer l.localesMu.Unlock()

	if loc, ok := l.locales[code]; ok {
		return loc
	}

	e, ok := l.entries[code]
	if !ok {
		return nil
	}

	var loc card.Localized
	if err := l.getJSON(ctx, e.URL, maxDataset, &loc); err != nil {
		l.Log.Warn("load a language file", "language", code, "error", err)
		return nil
	}

	l.locales[code] = &loc

	return &loc
}

// Run refreshes the dataset until ctx ends.
func (l *Loader) Run(ctx context.Context) {
	t := time.NewTicker(l.Interval)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}

		if err := l.Refresh(ctx); err != nil && ctx.Err() == nil {
			l.Log.Warn("refresh the dataset", "error", err)
		}
	}
}

func (l *Loader) getJSON(ctx context.Context, url string, limit int64, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}

	resp, err := l.HTTP.Do(req)
	if err != nil {
		return err
	}

	defer func() {
		if err := resp.Body.Close(); err != nil {
			l.Log.Warn("close the dataset response", "error", err)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}

	return json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(v)
}

// Match returns the card for a [name] in chat: an exact title or alias,
// else the shortest title that starts with the name. It never matches in
// the middle of a title, because chat brackets are often not card names.
func (s *Snapshot) Match(name string) (*card.Card, bool) {
	if s == nil {
		return nil, false
	}

	q := query.Fold(name)
	if len(q) < 3 {
		return nil, false
	}

	if c, ok := s.byName[q]; ok {
		return c, true
	}

	var best *card.Card

	for _, c := range s.cards {
		if strings.HasPrefix(c.Folded, q) && (best == nil || len(c.Folded) < len(best.Folded)) {
			best = c
		}
	}

	return best, best != nil
}
