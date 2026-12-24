// Package rulings shows the published rulings of a card in Discord: a select
// menu under a card answer, and the embed of the ruling that a person picks.
// The rulings come from the rulings feed of codex.keyforge.cards.
package rulings

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/rulingsfeed"
)

// MenuID is the custom ID of the rulings select menu.
const MenuID = "rulings"

// Discord limits of a select menu and an embed.
const (
	maxOptions     = 25
	maxLabel       = 100
	maxDescription = 4096
)

// Source is the part of the rulings feed loader that the bot uses.
type Source interface {
	Current() *rulingsfeed.Index
}

// Menu returns the select menu of the rulings of the cards, or nil when they
// have none. title names a card by ID, for the option descriptions.
func Menu(
	ix *rulingsfeed.Index,
	ids []string,
	title func(id string) string,
) []discordgo.MessageComponent {
	if ix == nil {
		return nil
	}

	rs := ix.Cards(ids)
	if len(rs) == 0 {
		return nil
	}

	opts := make([]discordgo.SelectMenuOption, 0, min(len(rs), maxOptions))

	for _, r := range rs[:min(len(rs), maxOptions)] {
		opts = append(opts, discordgo.SelectMenuOption{
			Label:       clip(oneLine(summary(r)), maxLabel),
			Value:       r.ID,
			Description: clip(kindName(r.Kind)+cardNames(r, title), maxLabel),
		})
	}

	placeholder := fmt.Sprintf("%d rulings", len(rs))
	if len(rs) == 1 {
		placeholder = "1 ruling"
	}

	if len(rs) > maxOptions {
		placeholder = fmt.Sprintf("%d of %d rulings", maxOptions, len(rs))
	}

	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.SelectMenu{
				MenuType: discordgo.StringSelectMenu, CustomID: MenuID,
				Placeholder: placeholder, Options: opts,
			},
		}},
	}
}

// Find returns the ruling with the ID.
func Find(ix *rulingsfeed.Index, id string) (rulingsfeed.Ruling, bool) {
	if ix == nil {
		return rulingsfeed.Ruling{}, false
	}

	for _, r := range ix.All() {
		if r.ID == id {
			return r, true
		}
	}

	return rulingsfeed.Ruling{}, false
}

// Embed returns the embed of a ruling: the question and the answer, and the
// kind, the date and the sources in the footer. cardURL links the title to
// the gallery page of a card ID.
func Embed(
	r rulingsfeed.Ruling,
	title func(id string) string,
	cardURL func(string) string,
) *discordgo.MessageEmbed {
	var b strings.Builder

	if r.Question != "" {
		b.WriteString("**Q:** " + r.Question + "\n\n**A:** ")
	}

	b.WriteString(r.Answer)

	e := &discordgo.MessageEmbed{
		Title:       clip(kindName(r.Kind)+cardNames(r, title), maxLabel*2),
		Description: clip(b.String(), maxDescription),
	}

	if len(r.Cards) > 0 {
		e.URL = cardURL(r.Cards[0])
	}

	var foot []string
	if r.Date != "" {
		foot = append(foot, r.Date)
	}

	for _, s := range r.Sources {
		foot = append(foot, s.Title)
	}

	if len(r.Sources) == 0 && r.Source != "" {
		foot = append(foot, r.Source)
	}

	if len(foot) > 0 {
		e.Footer = &discordgo.MessageEmbedFooter{Text: strings.Join(foot, " · ")}
	}

	return e
}

// summary is the text of a menu option: the question, or the answer of a
// ruling without one.
func summary(r rulingsfeed.Ruling) string {
	if r.Question != "" {
		return r.Question
	}

	return r.Answer
}

func kindName(k string) string {
	switch k {
	case rulingsfeed.KindFAQ:
		return "FAQ"
	case rulingsfeed.KindRuling:
		return "Ruling"
	default:
		return "Commentary"
	}
}

// cardNames is ": " and the titles of the cards of a ruling.
func cardNames(r rulingsfeed.Ruling, title func(id string) string) string {
	var names []string

	for _, id := range r.Cards {
		if t := title(id); t != "" {
			names = append(names, t)
		}
	}

	if len(names) == 0 {
		return ""
	}

	return ": " + strings.Join(names, ", ")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip cuts a text to n characters, with an ellipsis.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}

	return string([]rune(s)[:n-1]) + "…"
}
