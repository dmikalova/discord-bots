// Command discord-bots runs the Discord bots of keyforge.cards.
//
// Without MODE it is the Cloud Run service: it registers the slash commands
// and answers the interactions that Discord posts to it. With MODE=gateway it
// is the Cloud Run instance: it stays connected to the Discord Gateway and
// answers [card name] in messages.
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

	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/commands"
	"github.com/dmikalova/discord-bots/internal/config"
	"github.com/dmikalova/discord-bots/internal/gateway"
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

	if cfg.Mode == config.ModeGateway {
		return runGateway(ctx, cfg, loader, db, log)
	}

	return runService(ctx, cfg, loader, db, log)
}

// runService registers the commands and serves the interactions.
func runService(
	ctx context.Context,
	cfg config.Config,
	loader *cards.Loader,
	db *store.Store,
	log *slog.Logger,
) error {
	rest, err := discordgo.New("Bot " + cfg.Token)
	if err != nil {
		return fmt.Errorf("make the Discord client: %w", err)
	}

	rest.Client.Timeout = startupTimeout

	app, err := rest.Application("@me")
	if err != nil {
		return fmt.Errorf("read the Discord application: %w", err)
	}

	key, err := interactions.ParsePublicKey(app.VerifyKey)
	if err != nil {
		return err
	}

	changed, err := commands.Register(rest, app.ID, commands.All())
	if err != nil {
		// The old commands keep working. A deploy registers them again.
		log.Warn("register the commands", "error", err)
	} else if changed {
		log.Info("commands registered")
	}

	handler := &interactions.Handler{
		PublicKey: key,
		Cards:     loader,
		Settings:  db,
		Log:       log,
	}

	return serve(ctx, cfg.Port, server.New(handler), log)
}

// runGateway serves the startup probe and answers messages.
func runGateway(
	ctx context.Context,
	cfg config.Config,
	loader *cards.Loader,
	db *store.Store,
	log *slog.Logger,
) error {
	// The first workload to stop cancels the other, so Cloud Run restarts
	// the whole instance.
	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() error { return serve(gctx, cfg.Port, server.New(nil), log) })
	g.Go(func() error {
		bot := &gateway.Bot{Cards: loader, Settings: db, Log: log}
		return bot.Run(gctx, cfg.Token)
	})

	return g.Wait()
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
