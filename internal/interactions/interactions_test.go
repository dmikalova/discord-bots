package interactions

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/card"

	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/commands"
	"github.com/dmikalova/discord-bots/internal/decks"
	"github.com/dmikalova/discord-bots/internal/gallery"
	"github.com/dmikalova/discord-bots/internal/store"
)

type fakeCards struct{ s *cards.Snapshot }

func (f fakeCards) Current() *cards.Snapshot { return f.s }
func (fakeCards) Languages() []string        { return []string{"en", "de"} }
func (fakeCards) Localized(context.Context, string) *card.Localized {
	return nil
}

type fakeDecks struct{}

func (fakeDecks) Search(_ context.Context, q string, _ int) (*decks.Result, error) {
	switch q {
	case "house:mars":
		return &decks.Result{Total: 1234, Decks: []decks.Deck{{Name: "Otto"}}}, nil
	case "bad:":
		return nil, &decks.ErrQuery{Message: "unknown field bad"}
	case "slow":
		return nil, context.DeadlineExceeded
	}

	return &decks.Result{}, nil
}

func (fakeDecks) Fields(context.Context) ([]decks.Field, error) {
	return []decks.Field{{Name: "house", Desc: "A house"}, {Name: "set", Desc: "A set"}}, nil
}

type fakeGallery struct{}

func (fakeGallery) Search(_ context.Context, q string, _ int) (*gallery.Result, error) {
	switch q {
	case "type:action":
		return &gallery.Result{Total: 2, IDs: []string{"anger-brobnar", "gone"}}, nil
	case "hose:dis":
		return nil, &decks.ErrQuery{Message: "unknown field hose"}
	case "type:creature":
		return &gallery.Result{Total: 1234, IDs: []string{"anger-brobnar"}}, nil
	case `name:anger house:brobnar text:"steal 1" power>=3`:
		return &gallery.Result{Total: 1, IDs: []string{"anger-brobnar"}}, nil
	}

	return &gallery.Result{}, nil
}

func (fakeGallery) Fields(context.Context) ([]decks.Field, error) {
	return []decks.Field{
		{Name: "type"},
		{
			Name:   "house",
			Values: []string{"brobnar", "dis"},
			Labels: map[string]string{"dis": "Dis"},
		},
	}, nil
}

type fakeSettings struct{ m map[string]store.Settings }

func (f *fakeSettings) Get(_ context.Context, id string) (store.Settings, error) {
	if s, ok := f.m[id]; ok {
		return s, nil
	}

	return store.Default, nil
}

func (f *fakeSettings) Put(_ context.Context, id string, v store.Settings) error {
	f.m[id] = v
	return nil
}

func setup(t *testing.T) (*Handler, ed25519.PrivateKey, *fakeSettings) {
	t.Helper()

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	snap := cards.NewSnapshot(&card.Dataset{Cards: []card.Card{
		{ID: "anger-brobnar", Title: "Anger", Folded: "anger", Type: "action"},
	}})
	settings := &fakeSettings{m: map[string]store.Settings{}}

	return &Handler{
		PublicKey: pub,
		Cards:     fakeCards{snap},
		Decks:     fakeDecks{},
		Gallery:   fakeGallery{},
		Settings:  settings,
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, priv, settings
}

func post(
	t *testing.T,
	h http.Handler,
	priv ed25519.PrivateKey,
	body string,
) *discordgo.InteractionResponse {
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

	var resp discordgo.InteractionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}

	return &resp
}

func TestBadSignature(t *testing.T) {
	h, _, _ := setup(t)

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"type":1}`))
	req.Header.Set("X-Signature-Ed25519", strings.Repeat("00", 64))
	req.Header.Set("X-Signature-Timestamp", "1")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
}

func TestPing(t *testing.T) {
	h, priv, _ := setup(t)

	if resp := post(t, h, priv, `{"type":1}`); resp.Type != discordgo.InteractionResponsePong {
		t.Fatalf("type %d", resp.Type)
	}
}

func TestCard(t *testing.T) {
	h, priv, _ := setup(t)

	body := `{"type":2,"guild_id":"g","data":{"name":"card","options":[{"name":"name","type":3,"value":"anger"}]}}`

	resp := post(t, h, priv, body)
	if len(resp.Data.Embeds) != 1 || resp.Data.Embeds[0].Title != "Anger" {
		t.Fatalf("resp = %+v", resp.Data)
	}
}

func TestCardNotFound(t *testing.T) {
	h, priv, _ := setup(t)

	body := `{"type":2,"guild_id":"g","data":{"name":"card","options":[{"name":"name","type":3,"value":"zzzz"}]}}`

	resp := post(t, h, priv, body)
	if resp.Data.Flags != discordgo.MessageFlagsEphemeral ||
		!strings.Contains(resp.Data.Content, "zzzz") {
		t.Fatalf("resp = %+v", resp.Data)
	}
}

func TestAutocomplete(t *testing.T) {
	h, priv, _ := setup(t)

	body := `{"type":4,"data":{"name":"card","options":[{"name":"name","type":3,"value":"ang","focused":true}]}}`

	resp := post(t, h, priv, body)
	if len(resp.Data.Choices) != 1 || resp.Data.Choices[0].Name != "Anger" {
		t.Fatalf("choices = %+v", resp.Data.Choices)
	}

	body = `{"type":4,"data":{"name":"settings","options":[{"name":"language","type":3,"value":"deu","focused":true}]}}`

	resp = post(t, h, priv, body)
	if len(resp.Data.Choices) != 1 || resp.Data.Choices[0].Value != "de" {
		t.Fatalf("choices = %+v", resp.Data.Choices)
	}
}

func TestDeck(t *testing.T) {
	h, priv, _ := setup(t)

	cases := []struct {
		query, want string
		embeds      int
	}{
		{"house:mars", "1,234 decks match `house:mars`", 1},
		{"bad:", "unknown field bad", 0},
		{"slow", decks.SearchURL("slow"), 0},
		{"name:zzzz", "No deck matches", 0},
	}

	for _, tc := range cases {
		body := `{"type":2,"guild_id":"g","data":{"name":"deck","options":[` +
			`{"name":"query","type":3,"value":"` + tc.query + `"}]}}`

		resp := post(t, h, priv, body)
		if !strings.Contains(resp.Data.Content, tc.want) || len(resp.Data.Embeds) != tc.embeds {
			t.Errorf("%s: resp = %+v", tc.query, resp.Data)
		}
	}
}

func TestCardQuery(t *testing.T) {
	h, priv, _ := setup(t)

	cases := []struct {
		query, want string
		embeds      int
	}{
		{"type:action", "2 cards match `type:action`", 1},
		{"hose:dis", "unknown field hose", 0},
		{"type:none", "No card matches", 0},
	}

	for _, tc := range cases {
		body := `{"type":2,"guild_id":"g","data":{"name":"card","options":[` +
			`{"name":"name","type":3,"value":"` + tc.query + `"}]}}`

		resp := post(t, h, priv, body)
		if !strings.Contains(resp.Data.Content, tc.want) || len(resp.Data.Embeds) != tc.embeds {
			t.Errorf("%s: resp = %+v", tc.query, resp.Data)
		}
	}

	body := `{"type":4,"data":{"name":"card","options":[{"name":"name","type":3,"value":"house:mars ty","focused":true}]}}`

	resp := post(t, h, priv, body)
	if len(resp.Data.Choices) != 2 || resp.Data.Choices[1].Value != "house:mars type:" {
		t.Fatalf("choices = %+v", resp.Data.Choices)
	}
}

func TestDeckAutocomplete(t *testing.T) {
	h, priv, _ := setup(t)

	body := `{"type":4,"data":{"name":"deck","options":[{"name":"query","type":3,"value":"ho","focused":true}]}}`

	resp := post(t, h, priv, body)

	var values []string
	for _, c := range resp.Data.Choices {
		v, ok := c.Value.(string)
		if !ok {
			t.Fatalf("value %v is not a string", c.Value)
		}

		values = append(values, v)
	}

	if !slices.Contains(values, "house:") || slices.Contains(values, "set:") {
		t.Fatalf("choices = %q", values)
	}
}

func TestSettings(t *testing.T) {
	h, priv, settings := setup(t)

	body := `{"type":2,"guild_id":"g","data":{"name":"settings","options":[` +
		`{"name":"brackets","type":5,"value":false},{"name":"language","type":3,"value":"de"}]}}`

	resp := post(t, h, priv, body)
	if !strings.Contains(resp.Data.Content, "off") ||
		!strings.Contains(resp.Data.Content, "Deutsch") {
		t.Fatalf("content = %q", resp.Data.Content)
	}

	if got := settings.m["g"]; got.Brackets || got.Language != "de" {
		t.Fatalf("saved = %+v", got)
	}

	body = `{"type":2,"guild_id":"g","data":{"name":"settings","options":[{"name":"language","type":3,"value":"xx"}]}}`
	if resp := post(t, h, priv, body); !strings.Contains(resp.Data.Content, "xx") {
		t.Fatalf("content = %q", resp.Data.Content)
	}
}

func TestParsePublicKey(t *testing.T) {
	if _, err := ParsePublicKey(strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"", "zz", strings.Repeat("ab", 31)} {
		if _, err := ParsePublicKey(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestHelpNamesEveryCommand(t *testing.T) {
	h, priv, _ := setup(t)

	resp := post(t, h, priv, `{"type":2,"guild_id":"g","data":{"name":"help"}}`)
	if resp.Data == nil || resp.Data.Content != HelpText ||
		resp.Data.Flags != discordgo.MessageFlagsEphemeral {
		t.Fatalf("resp = %+v", resp)
	}

	for _, c := range commands.KeyForge() {
		if !strings.Contains(HelpText, "`/"+c.Name) {
			t.Errorf("/help does not name /%s", c.Name)
		}
	}
}

func TestCardFields(t *testing.T) {
	cases := []struct {
		opts map[string]string
		want string
	}{
		{map[string]string{"name": "anger"}, ""},
		{map[string]string{"name": "type:action"}, "type:action"},
		{map[string]string{"house": "mars", "type": "action"}, "house:mars type:action"},
		{
			map[string]string{"name": "Anger", "trait": "human", "power": "5", "armor": ">=1"},
			"name:Anger trait:human power:5 armor>=1",
		},
		{map[string]string{"text": `steal "1"`, "query": "-is:mv"}, `text:"steal 1" -is:mv`},
	}

	for _, tc := range cases {
		if got := cardQuery(tc.opts); got != tc.want {
			t.Errorf("cardQuery(%v) = %q, want %q", tc.opts, got, tc.want)
		}
	}
}

func TestCardFieldAnswers(t *testing.T) {
	h, priv, _ := setup(t)

	body := `{"type":2,"guild_id":"g","data":{"name":"card","options":[` +
		`{"name":"name","type":3,"value":"anger"},{"name":"house","type":3,"value":"brobnar"},` +
		`{"name":"text","type":3,"value":"steal 1"},{"name":"power","type":3,"value":">=3"}]}}`

	resp := post(t, h, priv, body)
	if !strings.Contains(resp.Data.Content, "1 card matches") ||
		len(resp.Data.Embeds) != 1 || resp.Data.Embeds[0].Title != "Anger" {
		t.Fatalf("one match: resp = %+v", resp.Data)
	}

	body = `{"type":2,"guild_id":"g","data":{"name":"card","options":[` +
		`{"name":"type","type":3,"value":"action"}]}}`

	resp = post(t, h, priv, body)
	if len(resp.Data.Embeds) != 1 || resp.Data.Embeds[0].Image == nil ||
		resp.Data.Embeds[0].Image.URL != gallery.GridURL("type:action") ||
		resp.Data.Embeds[0].Description != "Anger" {
		t.Fatalf("grid: resp = %+v", resp.Data.Embeds)
	}

	body = `{"type":2,"guild_id":"g","data":{"name":"card","options":[` +
		`{"name":"type","type":3,"value":"creature"}]}}`

	resp = post(t, h, priv, body)
	if len(resp.Data.Embeds) != 1 || resp.Data.Embeds[0].Description != "Anger · and 1,233 more" {
		t.Fatalf("more: resp = %+v", resp.Data.Embeds[0])
	}

	body = `{"type":2,"guild_id":"g","data":{"name":"card","options":[]}}`
	if resp = post(t, h, priv, body); resp.Data.Flags != discordgo.MessageFlagsEphemeral {
		t.Fatalf("no options: resp = %+v", resp.Data)
	}

	body = `{"type":4,"data":{"name":"card","options":[{"name":"house","type":3,"value":"di","focused":true}]}}`

	resp = post(t, h, priv, body)
	if len(resp.Data.Choices) != 1 || resp.Data.Choices[0].Name != "Dis (dis)" ||
		resp.Data.Choices[0].Value != "dis" {
		t.Fatalf("house choices = %+v", resp.Data.Choices)
	}
}

type fakeAssessments struct{ on map[string]string }

func (f *fakeAssessments) Assessments(_ context.Context, g string) (bool, error) {
	_, ok := f.on[g]
	return ok, nil
}

func (f *fakeAssessments) SetAssessments(_ context.Context, g string, on bool, by string) error {
	if on {
		f.on[g] = by
	} else {
		delete(f.on, g)
	}

	return nil
}

func TestAssessments(t *testing.T) {
	h, priv, _ := setup(t)
	fa := &fakeAssessments{on: map[string]string{}}
	h.Assessments, h.Owners = fa, []string{"owner"}

	send := func(user, opts string) string {
		t.Helper()

		body := `{"type":2,"guild_id":"g","member":{"user":{"id":"` + user + `"}},` +
			`"data":{"name":"assessments","options":[` + opts + `]}}`

		return post(t, h, priv, body).Data.Content
	}

	if got := send(
		"admin",
		`{"name":"on","type":5,"value":true}`,
	); !strings.Contains(
		got,
		"Only the owner",
	) ||
		len(fa.on) != 0 {
		t.Fatalf("a server admin turned it on: %q %v", got, fa.on)
	}

	if got := send(
		"owner",
		`{"name":"on","type":5,"value":true}`,
	); !strings.Contains(
		got,
		"Assessments: on",
	) ||
		fa.on["g"] != "owner" {
		t.Fatalf("owner on: %q %v", got, fa.on)
	}

	if got := send("owner", ""); !strings.Contains(got, "Assessments: on") {
		t.Fatalf("status: %q", got)
	}

	if got := send(
		"owner",
		`{"name":"on","type":5,"value":false}`,
	); !strings.Contains(
		got,
		"off",
	) ||
		len(fa.on) != 0 {
		t.Fatalf("owner off: %q %v", got, fa.on)
	}

	h.Assessments = nil
	if got := send("owner", ""); !strings.Contains(got, "off for this bot") {
		t.Fatalf("no store: %q", got)
	}
}
