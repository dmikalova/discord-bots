package interactions

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/card"

	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/commands"
	"github.com/dmikalova/discord-bots/internal/decks"
	"github.com/dmikalova/discord-bots/internal/gallery"
)

// gridCards is the number of card names in the answer to a /card query. The
// gallery grid image shows the same first cards.
const gridCards = 16

// cardQuery returns the gallery query of the /card options, or "" when the
// options name one card: a name that is not a query and no other field.
func cardQuery(opts map[string]string) string {
	var parts []string

	for _, f := range commands.CardFields {
		v := strings.TrimSpace(opts[f.Name])
		if v == "" {
			continue
		}

		switch {
		case f.Number && strings.ContainsAny(v[:1], "<>=!"):
			parts = append(parts, f.Name+v)
		default:
			parts = append(parts, f.Name+":"+quote(v))
		}
	}

	if q := strings.TrimSpace(opts[commands.OptQuery]); q != "" {
		parts = append(parts, q)
	}

	name := strings.TrimSpace(opts[commands.OptName])

	switch {
	case name != "" && gallery.IsQuery(name):
		parts = append([]string{name}, parts...)
	case name != "" && len(parts) > 0:
		parts = append([]string{"name:" + quote(name)}, parts...)
	}

	return strings.Join(parts, " ")
}

// quote puts a value with a space in double quotes. The query language has
// no escape for a double quote, so the value loses its own quotes.
func quote(v string) string {
	v = strings.ReplaceAll(v, `"`, "")
	if strings.ContainsAny(v, " \t") {
		return `"` + v + `"`
	}

	return v
}

// cardSearch runs a gallery query. One match shows the card. More matches
// show the number, the names of the first cards and the gallery grid image
// of them, with a link to the gallery search.
func (h *Handler) cardSearch(
	ctx context.Context,
	snap *cards.Snapshot,
	loc *card.Localized,
	q string,
) *discordgo.InteractionResponse {
	ctx, cancel := context.WithTimeout(ctx, deckBudget)
	defer cancel()

	r, err := h.Gallery.Search(ctx, q, gridCards)

	var bad *decks.ErrQuery

	switch {
	case errors.As(err, &bad):
		return private(fmt.Sprintf("The card query `%s` is not valid: %s", q, bad.Message))
	case err != nil:
		h.Log.Warn("search the cards", "error", err)

		return private("The card search did not answer in time. See the results at " +
			gallery.SearchURL(q))
	case r.Total == 0:
		return private(fmt.Sprintf("No card matches `%s`.", q))
	}

	content := fmt.Sprintf("%s %s `%s` · <%s>",
		humanize(r.Total), plural(r.Total, "card matches", "cards match"), q, gallery.SearchURL(q))

	var embeds []*discordgo.MessageEmbed

	if r.Total == 1 {
		if c, ok := snap.ByID(r.IDs[0]); ok {
			embeds = append(embeds, cards.Embed(snap, c, loc))
		}
	} else {
		embeds = append(embeds, gridEmbed(snap, r, q))
	}

	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content:         content,
			Embeds:          embeds,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	}
}

// gridEmbed is the answer to a query with several matches: the names of the
// first cards and the gallery grid image of the same cards.
func gridEmbed(snap *cards.Snapshot, r *gallery.Result, q string) *discordgo.MessageEmbed {
	var names []string

	for _, id := range r.IDs {
		if c, ok := snap.ByID(id); ok {
			names = append(names, c.Title)
		}
	}

	desc := strings.Join(names, " · ")
	if more := r.Total - len(r.IDs); more > 0 {
		desc += fmt.Sprintf(" · and %s more", humanize(more))
	}

	return &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("The first %d cards", len(r.IDs)),
		URL:         gallery.SearchURL(q),
		Description: desc,
		Image:       &discordgo.MessageEmbedImage{URL: gallery.GridURL(q)},
	}
}

// fieldChoices suggests the values of a /card field option that contain
// the typed text, with the label of each value when the gallery has one.
func (h *Handler) fieldChoices(ctx context.Context, name, typed string) []decks.Choice {
	if h.Gallery == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, completeBudget)
	defer cancel()

	fields, err := h.Gallery.Fields(ctx)
	if err != nil {
		h.Log.Warn("read the card fields", "error", err)

		return nil
	}

	typed = strings.ToLower(strings.TrimSpace(typed))

	var out []decks.Choice

	for _, f := range fields {
		if f.Name != name {
			continue
		}

		for _, v := range f.Values {
			label := v
			if l := f.Labels[v]; l != "" {
				label = l + " (" + v + ")"
			}

			if typed == "" || strings.Contains(strings.ToLower(label), typed) {
				out = append(out, decks.Choice{Name: label, Value: v})
			}
		}
	}

	return out[:min(maxChoices, len(out))]
}
