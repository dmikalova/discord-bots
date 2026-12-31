package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRoutes(t *testing.T) {
	called := false
	h := New(map[string]http.Handler{
		"keyforge": http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }),
	}, map[string]string{"keyforge": "https://discord.com/oauth2/authorize?client_id=42"})

	for _, path := range []string{"/", "/health", "/robots.txt"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))

		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", path, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, InvitePrefix+"keyforge", http.NoBody))

	if rec.Code != http.StatusFound {
		t.Errorf("GET /invite/keyforge = %d", rec.Code)
	}

	h.ServeHTTP(
		httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, InteractionsPrefix+"keyforge", http.NoBody),
	)

	if !called {
		t.Error("the interactions handler was not called")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, InteractionsPrefix+"other", http.NoBody))

	if rec.Code == http.StatusOK {
		t.Error("an unknown bot has an interactions endpoint")
	}

	rec = httptest.NewRecorder()
	New(
		nil,
		nil,
	).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, InteractionsPrefix+"keyforge", http.NoBody))

	if rec.Code == http.StatusOK {
		t.Error("the Gateway routes serve interactions")
	}
}

func TestInvite(t *testing.T) {
	const link = "https://discord.com/oauth2/authorize?client_id=42&scope=bot+applications.commands&permissions=7"

	h := New(nil, map[string]string{"keyforge": link})

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))

		return rec
	}

	// No auth and no cookie: a redirect to the invite link.
	rec := get(InvitePrefix + "keyforge")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != link {
		t.Errorf("invite = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// A bot with no token, or an unknown bot, has none.
	for _, path := range []string{InvitePrefix + "mklv", InvitePrefix, InvitePrefix + "keyforge/x"} {
		if rec := get(path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d", path, rec.Code)
		}
	}

	// The route has no body route besides GET.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, InvitePrefix+"keyforge", http.NoBody))

	if rec.Code == http.StatusFound {
		t.Error("a POST redirects")
	}

	// A few visits are no flood: the rate limit lets them through.
	for i := range 5 {
		if rec := get(InvitePrefix + "keyforge"); rec.Code != http.StatusFound {
			t.Fatalf("visit %d = %d", i, rec.Code)
		}
	}

	// The Gateway instance has no invite routes.
	rec = httptest.NewRecorder()
	New(
		nil,
		nil,
	).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, InvitePrefix+"keyforge", http.NoBody))

	if rec.Code != http.StatusNotFound {
		t.Errorf("gateway invite = %d", rec.Code)
	}
}
