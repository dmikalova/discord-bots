package gateway

import (
	"slices"
	"testing"
)

func TestNames(t *testing.T) {
	cases := map[string][]string{
		"play [Bad Penny] then [Anger]":       {"Bad Penny", "Anger"},
		"[anger] and [Anger] again":           {"anger"},
		"a [link](https://x.y) is not a card": nil,
		"`[Anger]` in code":                   nil,
		"```\n[Anger]\n``` then [Bad Penny]":  {"Bad Penny"},
		"[x] is too short":                    nil,
		"nested [[Anger]]":                    {"Anger"},
		"no brackets":                         nil,
	}

	for in, want := range cases {
		if got := Names(in); !slices.Equal(got, want) {
			t.Errorf("Names(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNamesLimit(t *testing.T) {
	in := ""
	for _, n := range []string{"aa", "bb", "cc", "dd", "ee", "ff", "gg", "hh", "ii", "jj", "kk", "ll"} {
		in += "[" + n + "] "
	}

	if got := Names(in); len(got) != MaxCards {
		t.Fatalf("got %d names, want %d", len(got), MaxCards)
	}
}
