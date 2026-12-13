// Package gateway keeps the keyforge bot connected to the Discord Gateway and
// answers [card name] and d[deck name] in messages.
package gateway

import (
	"regexp"
	"strings"
)

// MaxCards is the most cards that one message shows. Discord allows 10
// embeds in a message.
const MaxCards = 10

var (
	// codeBlock and inlineCode remove code, where brackets are not card names.
	codeBlock  = regexp.MustCompile("(?s)```.*?```")
	inlineCode = regexp.MustCompile("`[^`]*`")
	// bracket is one [name]. A "(" right after it is a Markdown link, which
	// is not a card name.
	bracket = regexp.MustCompile(`\[([^\[\]\n]{2,60})\](\()?`)
)

// MaxDecks is the most decks that one message shows. Each deck is a search
// on decks.keyforge.cards.
const MaxDecks = 3

// Lookups are the names in brackets of one message.
type Lookups struct {
	// Cards are the [card name] lookups, at most MaxCards.
	Cards []string
	// Decks are the d[deck name] lookups, at most MaxDecks.
	Decks []string
}

// Parse returns the distinct names in brackets of a message, in the order
// they appear. A bracket right after a "d" that starts a word is a deck.
func Parse(content string) Lookups {
	content = codeBlock.ReplaceAllString(content, "")
	content = inlineCode.ReplaceAllString(content, "")

	var out Lookups

	seen := map[string]bool{}

	for _, m := range bracket.FindAllStringSubmatchIndex(content, -1) {
		if m[4] >= 0 {
			continue
		}

		name := strings.TrimSpace(content[m[2]:m[3]])
		deck := isDeckPrefix(content, m[0])

		key := strings.ToLower(name)
		if deck {
			key = "d:" + key
		}

		if name == "" || seen[key] {
			continue
		}

		seen[key] = true

		switch {
		case deck && len(out.Decks) < MaxDecks:
			out.Decks = append(out.Decks, name)
		case !deck && len(out.Cards) < MaxCards:
			out.Cards = append(out.Cards, name)
		}
	}

	return out
}

// isDeckPrefix reports whether the [ at i follows a "d" or "D" that starts a
// word.
func isDeckPrefix(s string, i int) bool {
	if i < 1 || (s[i-1] != 'd' && s[i-1] != 'D') {
		return false
	}

	if i < 2 {
		return true
	}

	c := s[i-2]

	return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' &&
		c < 0x80
}
