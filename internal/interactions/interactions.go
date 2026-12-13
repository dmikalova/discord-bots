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
	"strings"

	"github.com/bwmarrin/discordgo"
	"github.com/dmikalova/keyforge-data/card"

	"github.com/dmikalova/discord-bots/internal/cards"
	"github.com/dmikalova/discord-bots/internal/commands"
	"github.com/dmikalova/discord-bots/internal/store"
)

// maxBody bounds an interaction. Discord sends a few kilobytes.
const maxBody = 1 << 20

// maxChoices is the most autocomplete choices that Discord shows.
const maxChoices = 25

// Cards is the part of the card loader that the handler uses.
type Cards interface {
	Current() *cards.Snapshot
	Languages() []string
	Localized(ctx context.Context, code string) *card.Localized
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
	Settings  Settings
	Log       *slog.Logger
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
		return h.autocomplete(in.ApplicationCommandData())
	case discordgo.InteractionApplicationCommand:
		data := in.ApplicationCommandData()

		switch data.Name {
		case commands.Card:
			return h.card(ctx, in.GuildID, data)
		case commands.Help:
			return private(HelpText)
		case commands.Settings:
			return h.settings(ctx, in.GuildID, data)
		}
	}

	return private("I do not know that command.")
}

func (h *Handler) autocomplete(
	data discordgo.ApplicationCommandInteractionData,
) *discordgo.InteractionResponse {
	var choices []*discordgo.ApplicationCommandOptionChoice

	for _, o := range data.Options {
		if !o.Focused {
			continue
		}

		typed := o.StringValue()

		switch o.Name {
		case commands.OptName:
			for _, c := range h.Cards.Current().Search(typed, maxChoices) {
				choices = append(
					choices,
					&discordgo.ApplicationCommandOptionChoice{Name: c.Title, Value: c.Title},
				)
			}
		case commands.OptLanguage:
			for _, code := range h.Cards.Languages() {
				name := LanguageName(code)
				if typed == "" ||
					strings.Contains(strings.ToLower(name+" "+code), strings.ToLower(typed)) {
					choices = append(
						choices,
						&discordgo.ApplicationCommandOptionChoice{Name: name, Value: code},
					)
				}
			}
		}
	}

	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices[:min(maxChoices, len(choices))]},
	}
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

	c, ok := snap.Find(opts[commands.OptName])
	if !ok {
		return private(fmt.Sprintf("No card matches %q.", opts[commands.OptName]))
	}

	lang := opts[commands.OptLanguage]
	if lang == "" && guildID != "" {
		s, err := h.Settings.Get(ctx, guildID)
		if err != nil {
			h.Log.Warn("read the server settings", "error", err)
		}

		lang = s.Language
	}

	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds: []*discordgo.MessageEmbed{
				cards.Embed(snap, c, h.Cards.Localized(ctx, lang)),
			},
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	}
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
			"[card name] in messages: %s\nCard language: %s",
			state,
			LanguageName(s.Language),
		),
	)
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
const HelpText = "**KF Cards** shows KeyForge cards from keyforge.cards.\n\n" +
	"- `/card <name>` shows a card. Pick a `language` to see the card in " +
	"another language.\n" +
	"- `[card name]` in a message shows that card. Put up to 10 names in " +
	"one message. The name can be the start of a card title.\n" +
	"- `/settings` lets members who can manage the server turn `[card name]` " +
	"off or set the card language of the server.\n" +
	"- `/help` shows this message.\n\n" +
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
