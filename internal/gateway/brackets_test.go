package gateway

import (
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	cases := map[string]Lookups{
		"play [Bad Penny] then [Anger]":       {Cards: []string{"Bad Penny", "Anger"}},
		"[anger] and [Anger] again":           {Cards: []string{"anger"}},
		"a [link](https://x.y) is not a card": {},
		"`[Anger]` in code":                   {},
		"```\n[Anger]\n``` then [Bad Penny]":  {Cards: []string{"Bad Penny"}},
		"[x] is too short":                    {},
		"nested [[Anger]]":                    {Cards: []string{"Anger"}},
		"no brackets":                         {},
		"my deck d[Otto the Ridiculous]":      {Decks: []string{"Otto the Ridiculous"}},
		"D[Otto] and [Anger]":                 {Cards: []string{"Anger"}, Decks: []string{"Otto"}},
		"d[Anger] and [Anger]":                {Cards: []string{"Anger"}, Decks: []string{"Anger"}},
		"word[Anger] is a card":               {Cards: []string{"Anger"}},
		"(d[Otto])":                           {Decks: []string{"Otto"}},
		"and[Anger]":                          {Cards: []string{"Anger"}},
	}

	for in, want := range cases {
		got := Parse(in)
		if !slices.Equal(got.Cards, want.Cards) || !slices.Equal(got.Decks, want.Decks) {
			t.Errorf("Parse(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestParseLimits(t *testing.T) {
	in := ""
	for _, n := range []string{"aa", "bb", "cc", "dd", "ee", "ff", "gg", "hh", "ii", "jj", "kk", "ll"} {
		in += "[" + n + "] d[" + n + "] "
	}

	got := Parse(in)
	if len(got.Cards) != MaxCards || len(got.Decks) != MaxDecks {
		t.Fatalf("got %d cards and %d decks, want %d and %d",
			len(got.Cards), len(got.Decks), MaxCards, MaxDecks)
	}
}
