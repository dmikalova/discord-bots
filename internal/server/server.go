// Package server holds the HTTP routes of the Discord bots.
package server

import (
	_ "embed"
	"io"
	"net/http"
	"slices"

	"github.com/dmikalova/project-standards/web/ratelimit"
)

// InteractionsPrefix starts the interactions endpoint of each bot:
// /interactions/<bot name>. Set it as the Interactions Endpoint URL in the
// Developer Portal.
const InteractionsPrefix = "/interactions/"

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
	Exempt:    slices.Concat(ratelimit.Default.Exempt, []string{InteractionsPrefix}),
}

// InvitePrefix starts the invite route of each bot: /invite/<bot name>.
const InvitePrefix = "/invite/"

// New returns the routes of the service. It maps each bot name to the
// handler of its interactions, and to the invite link of the bot (/invite/<bot>
// redirects to it). With no handlers it serves only the health check, which is
// all that the Gateway instance needs. The invite route has no auth: the link
// is public, and the per-IP limit covers it.
func New(interactions map[string]http.Handler, invites map[string]string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", health)
	mux.HandleFunc("GET /health", health)
	mux.HandleFunc("GET /robots.txt", robots)

	for name, h := range interactions {
		mux.Handle("POST "+InteractionsPrefix+name, h)
	}

	for name, link := range invites {
		mux.HandleFunc("GET "+InvitePrefix+name, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, link, http.StatusFound)
		})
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
