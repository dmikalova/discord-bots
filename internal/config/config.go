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
	"regexp"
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

// Config is the resolved runtime configuration.
type Config struct {
	Mode        string
	Port        string
	DatabaseURL string
	// Tokens maps a bot name to its bot token. A token is a credential: never
	// log it. Each bot reads its application ID and public key from Discord
	// with its token.
	Tokens map[string]string
	// LearnSecret is the bearer secret of the keyforge-learn bot API. Empty
	// turns the assessments posts off. It is a credential: never log it.
	LearnSecret string
}

// tokenKey matches the secret key of a bot token, such as
// KEYFORGE_BOT_TOKEN. The lower-case prefix is the bot name.
var tokenKey = regexp.MustCompile(`^([A-Z][A-Z0-9]*)_BOT_TOKEN$`)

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
	// The cloud-run-app module writes every secret as a JSON string.
	var s map[string]string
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
		DatabaseURL: strings.TrimSpace(s["DATABASE_URL_TRANSACTION"]),
		Tokens:      map[string]string{},
		LearnSecret: strings.TrimSpace(s["LEARN_BOT_SECRET"]),
	}

	for k, v := range s {
		m := tokenKey.FindStringSubmatch(k)
		if m == nil {
			continue
		}

		if v = strings.TrimSpace(v); v == "" {
			return Config{}, fmt.Errorf("%s is empty", k)
		}

		cfg.Tokens[strings.ToLower(m[1])] = v
	}

	switch {
	case cfg.DatabaseURL == "":
		return Config{}, errors.New("DATABASE_URL_TRANSACTION is empty")
	case len(cfg.Tokens) == 0:
		return Config{}, errors.New("no <NAME>_BOT_TOKEN secret")
	}

	return cfg, nil
}
