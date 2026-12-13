// Package decks searches decks.keyforge.cards through its JSON API, and
// suggests the fields of its query language.
package decks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/bwmarrin/discordgo"
)

// Site is the decks site.
const Site = "https://decks.keyforge.cards"

// fieldsTTL is how long the bot keeps the query fields. They change only
// with a release of the decks site.
const fieldsTTL = time.Hour

// maxBody bounds an answer of the decks API.
const maxBody = 1 << 20

// Deck is one deck of a search.
type Deck struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Set       string   `json:"set"`
	SetName   string   `json:"set_name"`
	Houses    []string `json:"houses"`
	Accolades int      `json:"accolades"`
	URL       string   `json:"url"`
	Decklist  string   `json:"decklist"`
}

// Result is one search.
type Result struct {
	Query string `json:"query"`
	Total int    `json:"total"`
	Decks []Deck `json:"decks"`
	Error string `json:"error"`
}

// Field is one field of the deck query language.
type Field struct {
	Name   string   `json:"name"`
	Alias  string   `json:"alias"`
	Desc   string   `json:"desc"`
	Values []string `json:"values"`
	Num    bool     `json:"num"`
	Sub    bool     `json:"sub"`
	// Labels are the names of the values, such as the set names.
	Labels map[string]string `json:"labels"`
}

// Client calls the decks API.
type Client struct {
	Base string
	HTTP *http.Client

	mu      sync.Mutex
	fields  []Field
	fetched time.Time
}

// NewClient returns a client of the decks site.
func NewClient() *Client {
	return &Client{Base: Site, HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// ErrQuery is a query that the decks site does not understand. Its text is
// for people.
type ErrQuery struct{ Message string }

func (e *ErrQuery) Error() string { return e.Message }

// Search runs a deck query and returns at most limit decks.
func (c *Client) Search(ctx context.Context, q string, limit int) (*Result, error) {
	u := c.Base + "/api/search?q=" + url.QueryEscape(q) + "&limit=" + strconv.Itoa(limit)

	var r Result

	status, err := c.GetJSON(ctx, u, &r)
	if err != nil {
		return nil, err
	}

	switch {
	case status == http.StatusBadRequest && r.Error != "":
		return nil, &ErrQuery{Message: r.Error}
	case status != http.StatusOK:
		return nil, fmt.Errorf("the deck search answered %d: %s", status, r.Error)
	}

	return &r, nil
}

// Fields returns the fields of the deck query language. It keeps them for
// an hour, and keeps the old fields when a new fetch fails.
func (c *Client) Fields(ctx context.Context) ([]Field, error) {
	c.mu.Lock()
	if c.fields != nil && time.Since(c.fetched) < fieldsTTL {
		defer c.mu.Unlock()

		return c.fields, nil
	}
	c.mu.Unlock()

	var d struct {
		Fields []Field `json:"fields"`
	}

	status, err := c.GetJSON(ctx, c.Base+"/api/complete", &d)
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("the deck fields answered %d", status)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if err != nil {
		if c.fields != nil {
			return c.fields, nil
		}

		return nil, err
	}

	c.fields, c.fetched = d.Fields, time.Now()

	return c.fields, nil
}

// GetJSON fetches a URL of the site and decodes its JSON answer into v. It
// returns the status, so a caller can read the error body of a 400.
func (c *Client) GetJSON(ctx context.Context, u string, v any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return 0, err
	}

	req.Header.Set("User-Agent", "KF Cards Discord bot (https://keyforge.cards)")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(v)

	if err := resp.Body.Close(); err != nil {
		return resp.StatusCode, fmt.Errorf("close the decks answer: %w", err)
	}

	if decodeErr != nil {
		return resp.StatusCode, errors.New("the decks site sent bad JSON")
	}

	return resp.StatusCode, nil
}

// NameCandidates is how many decks a name search reads, so that an exact
// name can win over a name that only has the same words.
const NameCandidates = 10

// NameQuery is the query of a deck name, as d[name] gives it. It is the
// same query as a name search on the decks site.
func NameQuery(name string) string {
	name = strings.TrimSpace(strings.ReplaceAll(name, `"`, ""))
	if name == "" {
		return ""
	}

	return `name:"` + name + `"`
}

// PickName returns the deck whose name has the same words as name, else
// the first deck.
func PickName(ds []Deck, name string) (Deck, bool) {
	if len(ds) == 0 {
		return Deck{}, false
	}

	want := strings.Join(nameWords(name), " ")
	for _, d := range ds {
		if strings.Join(nameWords(d.Name), " ") == want {
			return d, true
		}
	}

	return ds[0], true
}

// nameWords returns the lower-case runs of letters and digits of a name.
func nameWords(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// SearchURL is the search page of a query.
func SearchURL(q string) string {
	return Site + "/?q=" + url.QueryEscape(q)
}

// Embed is the Discord embed of a deck: its name, set and houses, its deck
// list image and a link to its page. houseName gives the name of a house
// slug.
func Embed(d Deck, houseName func(string) string) *discordgo.MessageEmbed {
	houses := make([]string, 0, len(d.Houses))
	for _, h := range d.Houses {
		houses = append(houses, houseName(h))
	}

	var parts []string
	if d.SetName != "" {
		parts = append(parts, d.SetName)
	}

	if len(houses) > 0 {
		parts = append(parts, strings.Join(houses, ", "))
	}

	desc := strings.Join(parts, " · ")

	e := &discordgo.MessageEmbed{
		Title:       d.Name,
		URL:         d.URL,
		Description: desc,
		Footer:      &discordgo.MessageEmbedFooter{Text: "decks.keyforge.cards"},
	}

	if d.Decklist != "" {
		e.Image = &discordgo.MessageEmbedImage{URL: d.Decklist}
	}

	return e
}
