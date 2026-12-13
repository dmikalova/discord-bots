package gallery

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dmikalova/discord-bots/internal/decks"
)

func TestSearch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "house:mars limit:3":
			_, _ = io.WriteString(w, `{"total":67,"cards":[{"id":"a-mars"},{"id":"b-mars"}]}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"unknown field"}`)
		}
	}))
	defer srv.Close()

	c := NewClient()
	c.Base = srv.URL

	r, err := c.Search(context.Background(), " house:mars ", 3)
	if err != nil || r.Total != 67 || len(r.IDs) != 2 || r.IDs[1] != "b-mars" {
		t.Fatalf("search = %+v, %v", r, err)
	}

	var bad *decks.ErrQuery
	if _, err := c.Search(context.Background(), "hose:mars", 3); !errors.As(err, &bad) {
		t.Fatalf("bad query err = %v", err)
	}
}

func TestIsQuery(t *testing.T) {
	for s, want := range map[string]bool{
		"Anger":             false,
		"Ortannu's Binding": false,
		"house:mars":        true,
		"power>=5":          true,
		"-type:action":      true,
		"card(n:troll)":     true,
	} {
		if got := IsQuery(s); got != want {
			t.Errorf("IsQuery(%q) = %v", s, got)
		}
	}
}
