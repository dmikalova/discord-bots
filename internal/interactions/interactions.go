// Package interactions answers the slash commands that Discord posts to the
// interactions endpoint of the keyforge bot.
package interactions

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/card"

	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/commands"
	"github.com/dmikalova/discord-bots/internal/decks"
	"github.com/dmikalova/discord-bots/internal/gallery"
	"github.com/dmikalova/discord-bots/internal/store"
)

// maxBody bounds an interaction. Discord sends a few kilobytes.
const maxBody = 1 << 20

// maxChoices is the most autocomplete choices that Discord shows.
const maxChoices = 25

// Discord waits 3 seconds for an answer. These budgets leave time to send
// the answer.
const (
	deckBudget     = 2300 * time.Millisecond
	completeBudget = 2 * time.Second
)

// maxDecks is the most decks that /deck shows, and the most cards that a
// /card query shows.
const maxDecks = 3

// Cards is the part of the card loader that the handler uses.
type Cards interface {
	Current() *cards.Snapshot
	Languages() []string
	Localized(ctx context.Context, code string) *card.Localized
}

// Decks is the part of the decks client that the bot uses.
type Decks interface {
	Search(ctx context.Context, q string, limit int) (*decks.Result, error)
	Fields(ctx context.Context) ([]decks.Field, error)
}

// Gallery is the part of the gallery client that /card uses.
type Gallery interface {
	Search(ctx context.Context, q string, limit int) (*gallery.Result, error)
	Fields(ctx context.Context) ([]decks.Field, error)
}

// Settings is the part of the store that the handler uses.
type Settings interface {
	Get(ctx context.Context, guildID string) (store.Settings, error)
	Put(ctx context.Context, guildID string, v store.Settings) error
}

// ParsePublicKey decodes the hex verify key of a Discord application.
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	key, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("the application verify key is not a 32-byte hex key")
	}

	return key, nil
}

// Handler answers the interactions of the keyforge bot.
type Handler struct {
	PublicKey ed25519.PublicKey
	Cards     Cards
	Decks     Decks
	Gallery   Gallery
	Settings  Settings
	// Assessments switches the assessments posts. Nil turns /assessments
	// off.
	Assessments Assessments
	// Owners are the Discord user IDs that own the application. Only they
	// may use /assessments.
	Owners []string
	Log    *slog.Logger
}

// Assessments is the part of the store that /assessments uses.
type Assessments interface {
	Assessments(ctx context.Context, guildID string) (bool, error)
	SetAssessments(ctx context.Context, guildID string, on bool, by string) error
}

// ServeHTTP checks the signature, then answers the interaction. Discord
// stops sending to an endpoint that accepts a bad signature, so a request
// that fails the check gets 401.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)

	if !discordgo.VerifyInteraction(r, h.PublicKey) {
		http.Error(w, "invalid request signature", http.StatusUnauthorized)
		return
	}

	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read the request", http.StatusBadRequest)
		return
	}

	var in discordgo.Interaction
	if err := json.Unmarshal(raw, &in); err != nil {
		http.Error(w, "parse the interaction", http.StatusBadRequest)
		return
	}

	resp := h.answer(r.Context(), &in)

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(resp); err != nil {
		h.Log.Warn("write the interaction response", "error", err)
	}
}

func (h *Handler) answer(
	ctx context.Context,
	in *discordgo.Interaction,
) *discordgo.InteractionResponse {
	switch in.Type {
	case discordgo.InteractionPing:
		return &discordgo.InteractionResponse{Type: discordgo.InteractionResponsePong}
	case discordgo.InteractionApplicationCommandAutocomplete:
		return h.autocomplete(ctx, in.ApplicationCommandData())
	case discordgo.InteractionApplicationCommand:
		data := in.ApplicationCommandData()

		switch data.Name {
		case commands.Card:
			return h.card(ctx, in.GuildID, data)
		case commands.Deck:
			return h.deck(ctx, data)
		case commands.Help:
			return private(HelpText)
		case commands.Settings:
			return h.settings(ctx, in.GuildID, data)
		case commands.Assessments:
			return h.assessments(ctx, in, data)
		}
	}

	return private("I do not know that command.")
}

func (h *Handler) autocomplete(
	ctx context.Context,
	data discordgo.ApplicationCommandInteractionData,
) *discordgo.InteractionResponse {
	var choices []*discordgo.ApplicationCommandOptionChoice

	for _, o := range data.Options {
		if o.Focused {
			choices = append(choices, h.optionChoices(ctx, data.Name, o.Name, o.StringValue())...)
		}
	}

	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices[:min(maxChoices, len(choices))]},
	}
}

// optionChoices suggests the values of one option of a command as the
// member types it.
func (h *Handler) optionChoices(
	ctx context.Context,
	command, option, typed string,
) []*discordgo.ApplicationCommandOptionChoice {
	switch option {
	case commands.OptName:
		if gallery.IsQuery(typed) && h.Gallery != nil {
			return discordChoices(h.queryChoices(ctx, h.Gallery, typed))
		}

		var out []*discordgo.ApplicationCommandOptionChoice
		for _, c := range h.Cards.Current().Search(typed, maxChoices) {
			out = append(
				out,
				&discordgo.ApplicationCommandOptionChoice{Name: c.Title, Value: c.Title},
			)
		}

		return out
	case commands.OptQuery:
		var src fieldSource = h.Decks
		if command == commands.Card {
			src = h.Gallery
		}

		return discordChoices(h.queryChoices(ctx, src, typed))
	case commands.OptLanguage:
		var out []*discordgo.ApplicationCommandOptionChoice

		for _, code := range h.Cards.Languages() {
			name := LanguageName(code)
			if typed == "" ||
				strings.Contains(strings.ToLower(name+" "+code), strings.ToLower(typed)) {
				out = append(
					out,
					&discordgo.ApplicationCommandOptionChoice{Name: name, Value: code},
				)
			}
		}

		return out
	}

	return discordChoices(h.fieldChoices(ctx, option, typed))
}

// discordChoices turns suggestions into autocomplete choices.
func discordChoices(cs []decks.Choice) []*discordgo.ApplicationCommandOptionChoice {
	out := make([]*discordgo.ApplicationCommandOptionChoice, 0, len(cs))

	for _, c := range cs {
		out = append(out, &discordgo.ApplicationCommandOptionChoice{Name: c.Name, Value: c.Value})
	}

	return out
}

func (h *Handler) card(
	ctx context.Context,
	guildID string,
	data discordgo.ApplicationCommandInteractionData,
) *discordgo.InteractionResponse {
	snap := h.Cards.Current()
	if snap == nil {
		return private("The card data is still loading. Try again in a minute.")
	}

	opts := options(data)
	name := strings.TrimSpace(opts[commands.OptName])

	lang := opts[commands.OptLanguage]
	if lang == "" && guildID != "" {
		s, err := h.Settings.Get(ctx, guildID)
		if err != nil {
			h.Log.Warn("read the server settings", "error", err)
		}

		lang = s.Language
	}

	loc := h.Cards.Localized(ctx, lang)

	if q := cardQuery(opts); q != "" && h.Gallery != nil {
		return h.cardSearch(ctx, snap, loc, q)
	}

	if name == "" {
		return private("Give a card name, or pick an option such as house or type.")
	}

	c, ok := snap.Find(name)
	if !ok {
		return private(fmt.Sprintf("No card matches %q.", name))
	}

	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds:          []*discordgo.MessageEmbed{cards.Embed(snap, c, loc)},
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	}
}

// plural picks the words for a count.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}

	return many
}

// fieldSource gives the fields of a query language.
type fieldSource interface {
	Fields(ctx context.Context) ([]decks.Field, error)
}

// queryChoices suggests the fields and values of a query language. Without
// the fields it offers only the query as typed.
func (h *Handler) queryChoices(ctx context.Context, src fieldSource, typed string) []decks.Choice {
	ctx, cancel := context.WithTimeout(ctx, completeBudget)
	defer cancel()

	fields, err := src.Fields(ctx)
	if err != nil {
		h.Log.Warn("read the query fields", "error", err)
	}

	return decks.Suggest(fields, typed)
}

func (h *Handler) deck(
	ctx context.Context,
	data discordgo.ApplicationCommandInteractionData,
) *discordgo.InteractionResponse {
	q := strings.TrimSpace(options(data)[commands.OptQuery])
	if q == "" {
		return private("Give a deck query, such as `house:mars`.")
	}

	ctx, cancel := context.WithTimeout(ctx, deckBudget)
	defer cancel()

	r, err := h.Decks.Search(ctx, q, maxDecks)

	var bad *decks.ErrQuery

	switch {
	case errors.As(err, &bad):
		return private(fmt.Sprintf("The deck query is not valid: %s", bad.Message))
	case err != nil:
		h.Log.Warn("search the decks", "error", err)

		return private("The deck search did not answer in time. See the results at " +
			decks.SearchURL(q))
	case r.Total == 0:
		return private(fmt.Sprintf("No deck matches `%s`.", q))
	}

	houseName := func(slug string) string { return slug }
	if snap := h.Cards.Current(); snap != nil {
		houseName = snap.HouseName
	}

	embeds := make([]*discordgo.MessageEmbed, 0, len(r.Decks))
	for _, d := range r.Decks {
		embeds = append(embeds, decks.Embed(d, houseName))
	}

	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf("%s %s `%s` · <%s>",
				humanize(r.Total), plural(r.Total, "deck matches", "decks match"), q,
				decks.SearchURL(q)),
			Embeds:          embeds,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	}
}

// humanize writes n with thousands separators.
func humanize(n int) string {
	s := strconv.Itoa(n)

	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}

	return s
}

func (h *Handler) settings(
	ctx context.Context,
	guildID string,
	data discordgo.ApplicationCommandInteractionData,
) *discordgo.InteractionResponse {
	if guildID == "" {
		return private("Use /settings in a server.")
	}

	s, err := h.Settings.Get(ctx, guildID)
	if err != nil {
		h.Log.Warn("read the server settings", "error", err)
		return private("I could not read the settings. Try again later.")
	}

	changed := false

	for _, o := range data.Options {
		switch o.Name {
		case commands.OptBrackets:
			s.Brackets = o.BoolValue()
			changed = true
		case commands.OptLanguage:
			code := o.StringValue()
			if !slices.Contains(h.Cards.Languages(), code) {
				return private(fmt.Sprintf("I do not have card images in %q.", code))
			}

			s.Language = code
			changed = true
		}
	}

	if changed {
		if err := h.Settings.Put(ctx, guildID, s); err != nil {
			h.Log.Warn("write the server settings", "error", err)
			return private("I could not save the settings. Try again later.")
		}
	}

	state := "off"
	if s.Brackets {
		state = "on"
	}

	return private(
		fmt.Sprintf(
			"[card name] and d[deck name] in messages: %s\nCard language: %s",
			state,
			LanguageName(s.Language),
		),
	)
}

// assessments turns the assessments posts of a server on or off. Only an
// owner of the bot may, so each server is turned on on purpose.
func (h *Handler) assessments(
	ctx context.Context,
	in *discordgo.Interaction,
	data discordgo.ApplicationCommandInteractionData,
) *discordgo.InteractionResponse {
	user := ""
	if in.Member != nil && in.Member.User != nil {
		user = in.Member.User.ID
	}

	switch {
	case in.GuildID == "":
		return private("Use /assessments in a server.")
	case h.Assessments == nil:
		return private("The assessments are off for this bot.")
	case user == "" || !slices.Contains(h.Owners, user):
		return private("Only the owner of the bot can turn the assessments on or off.")
	}

	for _, o := range data.Options {
		if o.Name != commands.OptOn {
			continue
		}

		if err := h.Assessments.SetAssessments(ctx, in.GuildID, o.BoolValue(), user); err != nil {
			h.Log.Warn("write the assessments switch", "error", err)
			return private("I could not save the change. Try again later.")
		}
	}

	on, err := h.Assessments.Assessments(ctx, in.GuildID)
	if err != nil {
		h.Log.Warn("read the assessments switch", "error", err)
		return private("I could not read the setting. Try again later.")
	}

	if !on {
		return private("Assessments: off. I post nothing in this server.")
	}

	return private("Assessments: on. Within a minute I post up to 10 rulings that wait for " +
		"review in the forum channel named #assessments. Make that forum if it does not exist, " +
		"and let me post in it.")
}

// options returns the string values of the options by name.
func options(data discordgo.ApplicationCommandInteractionData) map[string]string {
	out := map[string]string{}

	for _, o := range data.Options {
		if o.Type == discordgo.ApplicationCommandOptionString {
			out[o.Name] = o.StringValue()
		}
	}

	return out
}

// HelpText is the answer to /help. Name every command in it: a test checks
// this.
const HelpText = "**KF Cards** shows KeyForge cards and decks from " +
	"keyforge.cards.\n\n" +
	"- `/card <name>` shows a card. Pick a `language` to see the card in " +
	"another language. Pick options such as `house`, `type`, `trait` or " +
	"`power` instead, or type a gallery query such as `house:mars type:action`, " +
	"to see the first 18 cards that match in a grid.\n" +
	"- `[card name]` in a message shows that card. Put up to 10 names in " +
	"one message. The name can be the start of a card title.\n" +
	"- `/deck <query>` searches decks.keyforge.cards and shows the first 3 " +
	"decks. Type the query to get the field names, such as `house:` or " +
	"`card:`.\n" +
	"- `d[deck name]` in a message shows that deck. Put up to 3 decks in " +
	"one message. If no deck matches, the bot says so for 30 seconds.\n" +
	"- Edit or delete your message and the bot edits or deletes its " +
	"answer, for one hour.\n" +
	"- `/settings` lets members who can manage the server turn `[card name]` " +
	"and `d[deck name]` off or set the card language of the server.\n" +
	"- `/help` shows this message.\n" +
	"- `/assessments` is for the owner of the bot. It posts the rulings " +
	"that wait for review in the #assessments forum of the server.\n\n" +
	"More KeyForge tools: https://keyforge.cards"

// private is a message that only the member who used the command sees.
func private(text string) *discordgo.InteractionResponse {
	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content:         text,
			Flags:           discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	}
}

// languageNames are the names of the Master Vault languages in their own
// language.
var languageNames = map[string]string{
	"en":     "English",
	"de":     "Deutsch",
	"es":     "Español",
	"fr":     "Français",
	"it":     "Italiano",
	"ko":     "한국어",
	"pl":     "Polski",
	"pt":     "Português",
	"ru":     "Русский",
	"th":     "ไทย",
	"vi":     "Tiếng Việt",
	"zhhans": "简体中文",
	"zhhant": "繁體中文",
}

// LanguageName returns the name of a language code, or the code.
func LanguageName(code string) string {
	if n, ok := languageNames[code]; ok {
		return n
	}

	return code
}
