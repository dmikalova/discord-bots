// Command discord-bots runs the Discord bots of keyforge.cards and mklv.tech.
//
// Without MODE it is the Cloud Run service: it registers the slash commands
// and answers the interactions that Discord posts to it. With MODE=gateway it
// is the Cloud Run instance: it holds the Gateway connection of each bot that
// needs one. internal/bots lists the bots.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"
	"golang.org/x/sync/errgroup"

	"github.com/dmikalova/discord-bots/internal/bots"
	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/commands"
	"github.com/dmikalova/discord-bots/internal/config"
	"github.com/dmikalova/discord-bots/internal/decks"
	"github.com/dmikalova/discord-bots/internal/gallery"
	"github.com/dmikalova/discord-bots/internal/interactions"
	"github.com/dmikalova/discord-bots/internal/server"
	"github.com/dmikalova/discord-bots/internal/store"
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 20 * time.Second
	startupTimeout    = time.Minute
)

func main() {
	if err := run(); err != nil {
		slog.Error("discord-bots stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	secretsPath := flag.String(
		"secrets",
		config.DefaultSecretsPath,
		"path to the mounted config secret",
	)
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	cfg, err := config.Load(*secretsPath)
	if err != nil {
		return fmt.Errorf("load the configuration: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	loader := cards.NewLoader(log)

	startCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()

	if err := loader.Refresh(startCtx); err != nil {
		return fmt.Errorf("load the card data: %w", err)
	}

	go loader.Run(ctx)

	enabled, unknown := bots.Enabled(
		bots.All(bots.Deps{
			Cards:       loader,
			Decks:       decks.NewClient(),
			Gallery:     gallery.NewClient(),
			Settings:    db,
			Assessments: db,
			LearnSecret: cfg.LearnSecret,
			Log:         log,
		}),
		cfg.Tokens,
	)
	for _, name := range unknown {
		log.Warn("a bot token names no bot", "bot", name)
	}

	if cfg.Mode == config.ModeGateway {
		return runGateway(ctx, cfg, enabled, log)
	}

	return runService(ctx, cfg, enabled, log)
}

// runService registers the commands of each bot and serves their
// interactions.
func runService(
	ctx context.Context,
	cfg config.Config,
	enabled []bots.Bot,
	log *slog.Logger,
) error {
	handlers := map[string]http.Handler{}

	for _, b := range enabled {
		if b.Interactions == nil {
			continue
		}

		h, err := startBot(b, cfg.Tokens[b.Name], log)
		if err != nil {
			return fmt.Errorf("start the %s bot: %w", b.Name, err)
		}

		handlers[b.Name] = h
	}

	return serve(ctx, cfg.Port, server.New(handlers), log)
}

// startBot reads the application of a bot, registers its commands and
// returns its interactions handler.
func startBot(b bots.Bot, token string, log *slog.Logger) (http.Handler, error) {
	rest, err := discordgo.New("Bot " + token)
	if err != nil {
		return nil, fmt.Errorf("make the Discord client: %w", err)
	}

	rest.Client.Timeout = startupTimeout

	app, err := rest.Application("@me")
	if err != nil {
		return nil, fmt.Errorf("read the Discord application: %w", err)
	}

	key, err := interactions.ParsePublicKey(app.VerifyKey)
	if err != nil {
		return nil, err
	}

	changed, err := commands.Register(rest, app.ID, b.Commands)
	if err != nil {
		// The old commands keep working. A deploy registers them again.
		log.Warn("register the commands", "bot", b.Name, "error", err)
	} else if changed {
		log.Info("commands registered", "bot", b.Name)
	}

	return b.Interactions(key, owners(app)), nil
}

// runGateway serves the startup probe and holds the Gateway connection of
// each bot that needs one.
func runGateway(
	ctx context.Context,
	cfg config.Config,
	enabled []bots.Bot,
	log *slog.Logger,
) error {
	// The first workload to stop cancels the others, so Cloud Run restarts
	// the whole instance.
	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() error { return serve(gctx, cfg.Port, server.New(nil), log) })

	for _, b := range enabled {
		if b.Gateway == nil {
			continue
		}

		g.Go(func() error { return b.Gateway(gctx, cfg.Tokens[b.Name]) })
	}

	return g.Wait()
}

// owners returns the Discord user IDs that own an application: the owner,
// or each member of the team that owns it.
func owners(app *discordgo.Application) []string {
	var out []string

	if app.Team != nil {
		for _, m := range app.Team.Members {
			if m.User != nil {
				out = append(out, m.User.ID)
			}
		}

		return out
	}

	if app.Owner != nil {
		out = append(out, app.Owner.ID)
	}

	return out
}

func serve(ctx context.Context, port string, h http.Handler, log *slog.Logger) error {
	srv := &http.Server{
		Addr:              net.JoinHostPort("", port),
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
	}

	go func() {
		<-ctx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Warn("shut down the server", "error", err)
		}
	}()

	log.Info("listening", "port", port)

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}
