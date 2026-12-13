package decks

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

var testFields = []Field{
	{Name: "name", Desc: "Deck name"},
	{Name: "house", Alias: "h", Desc: "House", Values: []string{"brobnar", "dis", "mars"}},
	{
		Name:   "set",
		Desc:   "Set",
		Values: []string{"cota", "wc"},
		Labels: map[string]string{"wc": "Worlds Collide"},
	},
	{Name: "card", Desc: "Card query", Sub: true},
}

func values(cs []Choice) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Value)
	}

	return out
}

func TestSuggestFields(t *testing.T) {
	got := values(Suggest(testFields, "set:wc h"))
	want := []string{"set:wc h", "set:wc house:"}

	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %v, want %v", got, want)
	}

	if got := values(Suggest(testFields, "c")); len(got) != 2 || got[1] != "card(" {
		t.Errorf("sub field: %v", got)
	}

	if got := values(Suggest(testFields, "-ho")); len(got) != 2 || got[1] != "-house:" {
		t.Errorf("negated: %v", got)
	}

	if cs := Suggest(testFields, "ho"); !strings.Contains(cs[1].Name, "House") {
		t.Errorf("no description: %+v", cs)
	}
}

func TestSuggestValues(t *testing.T) {
	if got := values(
		Suggest(testFields, "house:m"),
	); strings.Join(
		got,
		"|",
	) != "house:m|house:mars" {
		t.Errorf("values: %v", got)
	}

	// A label matches too, and shows in the name.
	cs := Suggest(testFields, "set:worlds")
	if len(cs) != 2 || cs[1].Value != "set:wc" || !strings.Contains(cs[1].Name, "Worlds Collide") {
		t.Errorf("label: %+v", cs)
	}

	if got := values(
		Suggest(testFields, `card("x y") h:d`),
	); got[len(got)-1] != `card("x y") h:dis` {
		t.Errorf("after a sub query: %v", got)
	}

	if got := Suggest(testFields, "nosuch:x"); len(got) != 1 {
		t.Errorf("unknown field: %v", got)
	}
}

func TestSuggestEmpty(t *testing.T) {
	got := Suggest(testFields, "")
	if len(got) != len(testFields) {
		t.Errorf("empty query: %v", values(got))
	}
}

func TestSearch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "house:mars":
			_, _ = io.WriteString(
				w,
				`{"query":"house:mars","total":7,"decks":[{"id":"1","name":"A"}]}`,
			)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"unknown field nope"}`)
		}
	}))
	defer srv.Close()

	c := &Client{Base: srv.URL, HTTP: srv.Client()}

	r, err := c.Search(context.Background(), "house:mars", 3)
	if err != nil || r.Total != 7 || len(r.Decks) != 1 || r.Decks[0].Name != "A" {
		t.Fatalf("search: %+v, %v", r, err)
	}

	var qe *ErrQuery
	if _, err := c.Search(
		context.Background(),
		"nope:1",
		3,
	); !errors.As(err, &qe) ||
		qe.Message != "unknown field nope" {
		t.Errorf("bad query: %v", err)
	}
}

func TestFieldsCache(t *testing.T) {
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"fields":[{"name":"house"}]}`)
	}))
	defer srv.Close()

	c := &Client{Base: srv.URL, HTTP: srv.Client()}

	for range 3 {
		f, err := c.Fields(context.Background())
		if err != nil || len(f) != 1 || f[0].Name != "house" {
			t.Fatalf("fields: %v, %v", f, err)
		}
	}

	if calls.Load() != 1 {
		t.Errorf("%d fetches, want 1", calls.Load())
	}
}

func TestNameQueryAndEmbed(t *testing.T) {
	if got := NameQuery(` The "Grand" Deck `); got != `name:"The Grand Deck"` {
		t.Errorf("name query %q", got)
	}

	ds := []Deck{{Name: "Kjell, the Wild Century"}, {Name: "Wild “Century” Kjell"}}
	if d, ok := PickName(ds, "wild century kjell"); !ok || d.Name != ds[1].Name {
		t.Errorf("PickName = %q", d.Name)
	}

	if d, _ := PickName(ds, "kjell wild"); d.Name != ds[0].Name {
		t.Errorf("PickName without an exact name = %q", d.Name)
	}

	if _, ok := PickName(nil, "x"); ok {
		t.Error("PickName found a deck in no decks")
	}

	e := Embed(
		Deck{
			Name:     "D",
			URL:      "u",
			SetName:  "Worlds Collide",
			Houses:   []string{"dis", "mars"},
			Decklist: "img",
		},
		strings.ToUpper,
	)
	if e.Title != "D" || e.URL != "u" || e.Description != "Worlds Collide · DIS, MARS" ||
		e.Image.URL != "img" {
		t.Errorf("embed %+v", e)
	}

	if got := SearchURL("house:mars"); got != "https://decks.keyforge.cards/?q=house%3Amars" {
		t.Errorf("search URL %q", got)
	}
}
