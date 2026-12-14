// Package gallery searches gallery.keyforge.cards through its JSON API, so
// a /card query gives the same cards as the gallery.
package gallery

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dmikalova/discord-bots/internal/decks"
)

// Site is the card gallery.
const Site = "https://gallery.keyforge.cards"

// Result is one search: the IDs of the cards in the order of the gallery.
type Result struct {
	Query string
	// Total is the number of cards before the limit.
	Total int
	IDs   []string
}

// Client calls the gallery API. Fields come from the embedded client: the
// gallery has the same /api/complete as the decks site.
type Client struct {
	*decks.Client
}

// NewClient returns a client of the gallery.
func NewClient() *Client {
	return &Client{&decks.Client{Base: Site, HTTP: &http.Client{Timeout: 10 * time.Second}}}
}

// Search runs a card query and returns at most limit cards. The last
// limit:N of a query wins, so the bot adds its own.
func (c *Client) Search(ctx context.Context, q string, limit int) (*Result, error) {
	full := strings.TrimSpace(q) + " limit:" + strconv.Itoa(limit)

	var r struct {
		Total int    `json:"total"`
		Error string `json:"error"`
		Cards []struct {
			ID string `json:"id"`
		} `json:"cards"`
	}

	status, err := c.GetJSON(ctx, c.Base+"/api/cards?q="+url.QueryEscape(full), &r)
	if err != nil {
		return nil, err
	}

	switch {
	case status == http.StatusBadRequest && r.Error != "":
		return nil, &decks.ErrQuery{Message: r.Error}
	case status != http.StatusOK:
		return nil, fmt.Errorf("the card search answered %d", status)
	}

	out := &Result{Query: q, Total: r.Total}
	for _, card := range r.Cards {
		out.IDs = append(out.IDs, card.ID)
	}

	return out, nil
}

// SearchURL is the gallery page of a query.
func SearchURL(q string) string {
	return Site + "/?q=" + url.QueryEscape(q)
}

// GridURL returns the gallery image of the first 18 cards of a query, in
// rows of 6.
func GridURL(q string) string {
	return Site + "/grid.jpg?q=" + url.QueryEscape(q)
}

// IsQuery reports whether the text of /card is a query and not a card
// name: it has a field, a comparison, parentheses or a leading "-".
func IsQuery(s string) bool {
	s = strings.TrimSpace(s)

	return strings.ContainsAny(s, ":<>=()") || strings.HasPrefix(s, "-")
}
