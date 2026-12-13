package config

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	raw := `{"DATABASE_URL_TRANSACTION":"postgres://x","DISCORD_BOT_TOKEN":" t "}`

	cfg, err := parse([]byte(raw), "gateway", "")
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Mode != ModeGateway || cfg.Port != "8080" || cfg.Token != "t" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"not json": `{`,
		"no db":    `{"DISCORD_BOT_TOKEN":"t"}`,
		"no token": `{"DATABASE_URL_TRANSACTION":"x"}`,
	}

	for name, raw := range cases {
		if _, err := parse([]byte(raw), "", ""); err == nil {
			t.Errorf("%s: no error", name)
		}
	}

	_, err := parse([]byte(`{}`), "other", "")
	if err == nil || !strings.Contains(err.Error(), "MODE") {
		t.Errorf("unknown mode: %v", err)
	}
}

func TestErrorsHideTheToken(t *testing.T) {
	_, err := parse([]byte(`{"DISCORD_BOT_TOKEN":"secret-token"}`), "", "")
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("err = %v", err)
	}
}
