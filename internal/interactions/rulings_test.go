package interactions

import (
	"crypto/ed25519"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/rulingsfeed"
)

type fakeFeed struct{ ix *rulingsfeed.Index }

func (f fakeFeed) Current() *rulingsfeed.Index { return f.ix }

func feed() fakeFeed {
	return fakeFeed{rulingsfeed.NewIndex(&rulingsfeed.File{Rulings: []rulingsfeed.Ruling{{
		ID: "r1", Kind: rulingsfeed.KindFAQ, Question: "Can Anger ready a creature?",
		Answer: "Yes.", Cards: []string{"anger-brobnar"}, Date: "2024-03-05",
		Sources: []rulingsfeed.Source{{Title: "Rulebook"}},
	}}})}
}

// raw posts an interaction and returns the raw JSON answer, because the
// components do not decode into discordgo types.
func raw(t *testing.T, h http.Handler, priv ed25519.PrivateKey, body string) string {
	t.Helper()

	ts := "1700000000"
	sig := ed25519.Sign(priv, []byte(ts+body))
	req := httptest.NewRequest(http.MethodPost, "/interactions/keyforge", strings.NewReader(body))
	req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(sig))
	req.Header.Set("X-Signature-Timestamp", ts)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	return rec.Body.String()
}

func TestCardRulingsMenu(t *testing.T) {
	h, priv, _ := setup(t)
	h.Rulings = feed()

	got := raw(
		t,
		h,
		priv,
		`{"type":2,"guild_id":"g","data":{"name":"card","options":[{"name":"name","type":3,"value":"anger"}]}}`,
	)

	for _, want := range []string{`"custom_id":"rulings"`, `"value":"r1"`, "Can Anger ready a creature?", "1 ruling"} {
		if !strings.Contains(got, want) {
			t.Errorf("answer has no %s: %s", want, got)
		}
	}
}

func TestRulingPick(t *testing.T) {
	h, priv, _ := setup(t)
	h.Rulings = feed()

	resp := post(
		t,
		h,
		priv,
		`{"type":3,"guild_id":"g","data":{"custom_id":"rulings","component_type":3,"values":["r1"]}}`,
	)

	if resp.Type != discordgo.InteractionResponseChannelMessageWithSource ||
		len(resp.Data.Embeds) != 1 {
		t.Fatalf("resp = %+v", resp)
	}

	e := resp.Data.Embeds[0]
	if e.Title != "FAQ: Anger" || !strings.Contains(e.Description, "**A:** Yes.") ||
		e.Footer == nil || e.Footer.Text != "2024-03-05 · Rulebook" {
		t.Errorf("embed = %+v, footer %+v", e, e.Footer)
	}

	resp = post(
		t,
		h,
		priv,
		`{"type":3,"guild_id":"g","data":{"custom_id":"rulings","component_type":3,"values":["gone"]}}`,
	)
	if resp.Data == nil || resp.Data.Flags&discordgo.MessageFlagsEphemeral == 0 {
		t.Errorf("a gone ruling: %+v", resp.Data)
	}
}
