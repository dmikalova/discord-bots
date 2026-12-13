package cards

import (
	"slices"
	"strings"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/card"
)

// Printing returns the printing to show: the newest printing with an image
// that is not a maverick render, else the newest printing with an image.
func Printing(c *card.Card) *card.Printing {
	var fallback *card.Printing

	for i := range slices.Backward(c.Printings) {
		p := &c.Printings[i]
		if p.Image == "" {
			continue
		}

		if !p.Maverick {
			return p
		}

		if fallback == nil {
			fallback = p
		}
	}

	return fallback
}

// Embed returns the Discord embed of a card: its title, its image in the
// language when the printing has one, and a link to its gallery page. A nil
// loc is English.
func Embed(s *Snapshot, c *card.Card, loc *card.Localized) *discordgo.MessageEmbed {
	title := loc.Title(c)

	e := &discordgo.MessageEmbed{
		Title: title,
		URL:   GalleryURL + c.ID,
	}

	if p := Printing(c); p != nil {
		image := p.Image
		if t := loc.Printing(c, p); t.Image != "" {
			image = t.Image
		}

		e.Image = &discordgo.MessageEmbedImage{URL: card.ImageBase + image}
	}

	var facts []string
	if h := s.Houses[c.House]; h != "" {
		facts = append(facts, h)
	}

	if c.Type != "" {
		facts = append(facts, strings.ToUpper(c.Type[:1])+c.Type[1:])
	}

	if title != c.Title {
		facts = append(facts, c.Title)
	}

	if len(facts) > 0 {
		e.Footer = &discordgo.MessageEmbedFooter{Text: strings.Join(facts, " · ")}
	}

	return e
}
