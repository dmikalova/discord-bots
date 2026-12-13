// Package server holds the HTTP routes of the Discord bots.
package server

import (
	_ "embed"
	"io"
	"net/http"
	"slices"

	"github.com/dmikalova/project-standards/web/ratelimit"
)

// InteractionsPath is the interactions endpoint of the bot. Set it as the
// Interactions Endpoint URL in the Developer Portal.
const InteractionsPath = "/interactions"

// robotsTxt is the crawler policy. It is shared by the mklv services, so
// change it in all of them together.
//
//go:embed robots.txt
var robotsTxt []byte

// limits are the per-IP request limits (project-standards ADR 0010). Every
// interaction comes from a few Discord addresses, so the interactions skip
// the limit. Their Ed25519 signature check rejects other callers.
var limits = ratelimit.Config{
	PerSecond: ratelimit.Default.PerSecond,
	Burst:     ratelimit.Default.Burst,
	PerHour:   ratelimit.Default.PerHour,
	Exempt:    slices.Concat(ratelimit.Default.Exempt, []string{InteractionsPath}),
}

// New returns the routes of the service. A nil interactions handler serves
// only the health check, which is all that the Gateway instance needs.
func New(interactions http.Handler) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", health)
	mux.HandleFunc("GET /health", health)
	mux.HandleFunc("GET /robots.txt", robots)

	if interactions != nil {
		mux.Handle("POST "+InteractionsPath, interactions)
	}

	return ratelimit.Wrap(mux, limits)
}

// health answers the startup probe and the warming service.
func health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ok\n")
}

func robots(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(robotsTxt)
}
