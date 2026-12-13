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
	})

	for _, path := range []string{"/", "/health", "/robots.txt"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))

		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", path, rec.Code)
		}
	}

	h.ServeHTTP(
		httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, InteractionsPrefix+"keyforge", http.NoBody),
	)

	if !called {
		t.Error("the interactions handler was not called")
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, InteractionsPrefix+"other", http.NoBody))

	if rec.Code == http.StatusOK {
		t.Error("an unknown bot has an interactions endpoint")
	}

	rec = httptest.NewRecorder()
	New(
		nil,
	).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, InteractionsPrefix+"keyforge", http.NoBody))

	if rec.Code == http.StatusOK {
		t.Error("the Gateway routes serve interactions")
	}
}
