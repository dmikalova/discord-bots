// Package config loads the runtime settings of the Discord bots.
//
// Cloud Run delivers every secret as one JSON object mounted at
// /secrets/config.json by the cloud-run-app module. The Gateway instance
// mounts the same secret. Nothing sensitive arrives through the environment.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultSecretsPath is where the infrastructure modules mount the config
// secret.
const DefaultSecretsPath = "/secrets/config.json"

// The modes of the image. The infrastructure sets MODE on the Gateway
// instance. The service has no MODE.
const (
	ModeService = ""
	ModeGateway = "gateway"
)

// Config is the resolved runtime configuration. The bot reads its
// application ID and public key from Discord at boot, so the token is the only
// Discord value in the secret.
type Config struct {
	Mode        string
	Port        string
	DatabaseURL string
	// Token is the bot token. It is a credential: never log it.
	Token string
}

// secrets mirrors the JSON written by the cloud-run-app module's secrets map.
type secrets struct {
	DatabaseURLTransaction string `json:"DATABASE_URL_TRANSACTION"`
	Token                  string `json:"DISCORD_BOT_TOKEN"`
}

// Load reads the mounted secret and the environment, then validates both.
func Load(path string) (Config, error) {
	if path == "" {
		path = DefaultSecretsPath
	}

	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return Config{}, fmt.Errorf("read the secrets file %s: %w", path, err)
	}

	return parse(raw, os.Getenv("MODE"), os.Getenv("PORT"))
}

func parse(raw []byte, mode, port string) (Config, error) {
	var s secrets
	if err := json.Unmarshal(raw, &s); err != nil {
		return Config{}, errors.New("parse the secrets file: invalid JSON")
	}

	if mode != ModeService && mode != ModeGateway {
		return Config{}, fmt.Errorf("unknown MODE %q", mode)
	}

	if port == "" {
		port = "8080"
	}

	cfg := Config{
		Mode:        mode,
		Port:        port,
		DatabaseURL: strings.TrimSpace(s.DatabaseURLTransaction),
		Token:       strings.TrimSpace(s.Token),
	}

	switch {
	case cfg.DatabaseURL == "":
		return Config{}, errors.New("DATABASE_URL_TRANSACTION is empty")
	case cfg.Token == "":
		return Config{}, errors.New("DISCORD_BOT_TOKEN is empty")
	}

	return cfg, nil
}
