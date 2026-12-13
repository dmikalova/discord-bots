// Package commands defines the slash commands of the keyforge bot and
// registers the commands of any bot with Discord.
package commands

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/bwmarrin/discordgo"
)

// The command and option names. Discord sends them back in each interaction.
const (
	Card     = "card"
	Deck     = "deck"
	Help     = "help"
	Settings = "settings"

	OptName     = "name"
	OptQuery    = "query"
	OptLanguage = "language"
	OptBrackets = "brackets"
)

// manageServer limits /settings to the members who may manage the server.
// A server admin can change it in the server's Integrations settings.
var manageServer = int64(discordgo.PermissionManageGuild)

// KeyForge returns the slash commands of the keyforge bot.
func KeyForge() []*discordgo.ApplicationCommand {
	guildOnly := []discordgo.InteractionContextType{discordgo.InteractionContextGuild}

	return []*discordgo.ApplicationCommand{
		{
			Name:        Card,
			Description: "Show a KeyForge card",
			Contexts:    &guildOnly,
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:         discordgo.ApplicationCommandOptionString,
					Name:         OptName,
					Description:  "A card name, or a gallery query such as house:mars type:action",
					Required:     true,
					Autocomplete: true,
				},
				{
					Type:         discordgo.ApplicationCommandOptionString,
					Name:         OptLanguage,
					Description:  "The language of the card image",
					Autocomplete: true,
				},
			},
		},
		{
			Name:        Deck,
			Description: "Search the KeyForge decks of decks.keyforge.cards",
			Contexts:    &guildOnly,
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:         discordgo.ApplicationCommandOptionString,
					Name:         OptQuery,
					Description:  "A deck query, such as house:mars set:mm",
					Required:     true,
					Autocomplete: true,
				},
			},
		},
		{
			Name:        Help,
			Description: "Show what the bot can do",
			Contexts:    &guildOnly,
		},
		{
			Name:                     Settings,
			Description:              "Change how the bot works in this server",
			Contexts:                 &guildOnly,
			DefaultMemberPermissions: &manageServer,
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:        discordgo.ApplicationCommandOptionBoolean,
					Name:        OptBrackets,
					Description: "Answer [card name] and d[deck name] in messages",
				},
				{
					Type:         discordgo.ApplicationCommandOptionString,
					Name:         OptLanguage,
					Description:  "The default language of the card images",
					Autocomplete: true,
				},
			},
		},
	}
}

// Session is the part of a discordgo session that Register uses.
type Session interface {
	ApplicationCommands(
		appID, guildID string,
		options ...discordgo.RequestOption,
	) ([]*discordgo.ApplicationCommand, error)
	ApplicationCommandBulkOverwrite(
		appID, guildID string,
		cmds []*discordgo.ApplicationCommand,
		options ...discordgo.RequestOption,
	) ([]*discordgo.ApplicationCommand, error)
}

// Register overwrites the global commands when they differ from want.
// Discord limits command updates, so an unchanged set is not sent again.
func Register(s Session, appID string, want []*discordgo.ApplicationCommand) (bool, error) {
	have, err := s.ApplicationCommands(appID, "")
	if err != nil {
		return false, fmt.Errorf("list the commands: %w", err)
	}

	if same(have, want) {
		return false, nil
	}

	if _, err := s.ApplicationCommandBulkOverwrite(appID, "", want); err != nil {
		return false, fmt.Errorf("register the commands: %w", err)
	}

	return true, nil
}

// shape is the part of a command that Register sets.
type shape struct {
	Name        string                                `json:"name"`
	Description string                                `json:"description"`
	Permissions *int64                                `json:"permissions"`
	Contexts    []discordgo.InteractionContextType    `json:"contexts"`
	Options     []*discordgo.ApplicationCommandOption `json:"options"`
}

func same(have, want []*discordgo.ApplicationCommand) bool {
	norm := func(cmds []*discordgo.ApplicationCommand) map[string]string {
		out := make(map[string]string, len(cmds))

		for _, c := range cmds {
			sh := shape{
				Name:        c.Name,
				Description: c.Description,
				Permissions: c.DefaultMemberPermissions,
				Options:     c.Options,
			}
			if c.Contexts != nil {
				sh.Contexts = *c.Contexts
			}

			b, err := json.Marshal(sh)
			if err != nil {
				return nil
			}

			out[c.Name] = string(b)
		}

		return out
	}

	return reflect.DeepEqual(norm(have), norm(want))
}
