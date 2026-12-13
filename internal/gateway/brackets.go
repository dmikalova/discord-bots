// Package gateway keeps the keyforge bot connected to the Discord Gateway and
// answers [card name] in messages.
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

// Names returns the distinct card names in [brackets] in a message, in the
// order they appear, at most MaxCards.
func Names(content string) []string {
	content = codeBlock.ReplaceAllString(content, "")
	content = inlineCode.ReplaceAllString(content, "")

	var out []string

	seen := map[string]bool{}

	for _, m := range bracket.FindAllStringSubmatch(content, -1) {
		if m[2] != "" {
			continue
		}

		name := strings.TrimSpace(m[1])
		key := strings.ToLower(name)

		if name == "" || seen[key] {
			continue
		}

		seen[key] = true
		out = append(out, name)

		if len(out) == MaxCards {
			break
		}
	}

	return out
}
