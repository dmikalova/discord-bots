package bots

import (
	"log/slog"
	"slices"
	"testing"
)

func TestEnabled(t *testing.T) {
	all := []Bot{{Name: "keyforge"}, {Name: "mklv"}}

	enabled, unknown := Enabled(all, map[string]string{"keyforge": "k", "zeta": "z", "alpha": "a"})

	if len(enabled) != 1 || enabled[0].Name != "keyforge" {
		t.Errorf("enabled = %+v", enabled)
	}

	if !slices.Equal(unknown, []string{"alpha", "zeta"}) {
		t.Errorf("unknown = %v", unknown)
	}
}

func TestAllHaveUniqueNames(t *testing.T) {
	seen := map[string]bool{}

	for _, b := range All(Deps{Log: slog.Default()}) {
		if b.Name == "" || seen[b.Name] {
			t.Errorf("bad or repeated name %q", b.Name)
		}

		seen[b.Name] = true
	}
}
