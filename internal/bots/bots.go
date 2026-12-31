// Package bots lists the Discord applications that this process serves.
//
// Each bot is one Discord application with its own token, slash commands,
// interactions endpoint and, if it needs one, Gateway connection. The
// service and the Gateway instance serve every bot, so a new bot needs a
// new entry here and a <NAME>_BOT_TOKEN secret, not a new deployment.
package bots

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/bwmarrin/discordgo"
	"golang.org/x/sync/errgroup"

	"github.com/dmikalova/discord-bots/internal/assessments"
	"github.com/dmikalova/discord-bots/internal/commands"
	"github.com/dmikalova/discord-bots/internal/gateway"
	"github.com/dmikalova/discord-bots/internal/interactions"
	"github.com/dmikalova/discord-bots/internal/rulings"
)

// Bot is one Discord application.
type Bot struct {
	// Name is the lower-case prefix of its token secret and the last part of
	// its interactions endpoint: /interactions/<name>.
	Name string
	// Commands are its slash commands. The service registers them at boot.
	Commands []*discordgo.ApplicationCommand
	// Interactions makes the handler of its interactions endpoint from the
	// public key of the application. Nil means no endpoint.
	Interactions func(key ed25519.PublicKey) http.Handler
	// Gateway holds its Gateway connection until ctx ends. Nil means the bot
	// needs no Gateway. Only message content needs the Gateway.
	Gateway func(ctx context.Context, token string) error
	// Permissions are the permissions of its invite link (/invite/<name>). Leave
	// out what only one channel needs: an admin gives the bot the rest on that
	// channel.
	Permissions int64
}

// Deps are the shared parts that the bots use.
type Deps struct {
	Cards    interactions.Cards
	Decks    interactions.Decks
	Gallery  interactions.Gallery
	Settings interactions.Settings
	// Rulings are the published rulings for the rulings menu. Nil shows
	// no menu.
	Rulings rulings.Source
	// Assessments is the store of the assessments posts. Nil turns them off.
	Assessments assessments.Store
	// CodexSecret is the bearer secret of the Codex bot API. Empty turns
	// the assessments posts off.
	CodexSecret string
	Log         *slog.Logger
}

// All returns every bot that this process knows. A bot runs only if its
// token secret exists.
func All(d Deps) []Bot {
	return []Bot{keyForge(d)}
}

// Enabled returns the bots that have a token, and the sorted names of the
// tokens that match no bot.
func Enabled(all []Bot, tokens map[string]string) (enabled []Bot, unknown []string) {
	known := map[string]bool{}

	for _, b := range all {
		known[b.Name] = true

		if tokens[b.Name] != "" {
			enabled = append(enabled, b)
		}
	}

	for name := range tokens {
		if !known[name] {
			unknown = append(unknown, name)
		}
	}

	slices.Sort(unknown)

	return enabled, unknown
}

// keyForgePermissions are the permissions of the invite of the keyforge bot.
// Manage Channels and Manage Threads (Manage Posts) are not in it, because
// server-wide they would let the bot edit every channel: an admin gives them on
// the Codex Manager forum only.
const keyForgePermissions int64 = discordgo.PermissionViewChannel |
	discordgo.PermissionSendMessages |
	discordgo.PermissionEmbedLinks |
	discordgo.PermissionAttachFiles |
	discordgo.PermissionReadMessageHistory |
	discordgo.PermissionUseApplicationCommands |
	discordgo.PermissionSendMessagesInThreads

// InviteURL is the link that adds a bot with the application ID to a server, with
// the permissions of the bot.
func (b Bot) InviteURL(applicationID string) string {
	return "https://discord.com/oauth2/authorize?client_id=" + url.QueryEscape(applicationID) +
		"&scope=bot+applications.commands&permissions=" + strconv.FormatInt(b.Permissions, 10)
}

// keyForge is the public bot of keyforge.cards. It is in the same Discord
// application as the keyforge.cards Discord sign-in.
func keyForge(d Deps) Bot {
	gw := &gateway.Bot{
		Cards:    d.Cards,
		Decks:    d.Decks,
		Settings: d.Settings,
		Rulings:  d.Rulings,
		Log:      d.Log.With("bot", "keyforge"),
	}

	return Bot{
		Name:        "keyforge",
		Permissions: keyForgePermissions,
		Commands:    commands.KeyForge(),
		Interactions: func(key ed25519.PublicKey) http.Handler {
			return &interactions.Handler{
				PublicKey: key,
				Cards:     d.Cards,
				Decks:     d.Decks,
				Gallery:   d.Gallery,
				Settings:  d.Settings,
				Rulings:   d.Rulings,
				Log:       d.Log.With("bot", "keyforge"),
			}
		},
		Gateway: func(ctx context.Context, token string) error {
			if d.Assessments == nil || d.CodexSecret == "" {
				return gw.Run(ctx, token)
			}

			rest, err := discordgo.New("Bot " + token)
			if err != nil {
				return fmt.Errorf("make the Discord client: %w", err)
			}

			// A rate limit must not stall the poster: it keeps the pause itself.
			rest.ShouldRetryOnRateLimit = false

			p := &assessments.Poster{
				Secret:  d.CodexSecret,
				HTTP:    &http.Client{Timeout: 20 * time.Second},
				Store:   d.Assessments,
				Discord: rest,
				Log:     d.Log.With("bot", "keyforge", "part", "assessments"),
			}

			g, gctx := errgroup.WithContext(ctx)
			g.Go(func() error { return gw.Run(gctx, token) })
			g.Go(func() error { return p.Run(gctx) })

			return g.Wait()
		},
	}
}
