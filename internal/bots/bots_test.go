package bots

import (
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestEnabled(t *testing.T) {
	all := []Bot{{Name: "keyforge"}, {Name: "mklv"}}

	enabled, unknown := Enabled(all, map[string]string{"keyforge": "k", "zeta": "z", "alpha": "a"})

	if len(enabled) != 1 || enabled[0].Name != "keyforge" {
		t.Errorf("enabled = %+v", enabled)
	}

	if !slices.Equal(unknown, []string{"alpha", "zeta"}) {
		t.Errorf("unknown = %v", unknown)
	}
}

func TestAllHaveUniqueNames(t *testing.T) {
	seen := map[string]bool{}

	for _, b := range All(Deps{Log: slog.Default()}) {
		if b.Name == "" || seen[b.Name] {
			t.Errorf("bad or repeated name %q", b.Name)
		}

		seen[b.Name] = true
	}
}

// The invite of the keyforge bot asks for these permissions and no more: Manage
// Channels and Manage Threads are for the Codex Manager forum only.
func TestKeyForgeInvite(t *testing.T) {
	const want = 277025508352

	b := keyForge(Deps{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if b.Permissions != want {
		t.Fatalf("permissions %d, want %d", b.Permissions, want)
	}

	// The named permissions add up to the number that the invite shows.
	sum := int64(discordgo.PermissionViewChannel + discordgo.PermissionSendMessages +
		discordgo.PermissionEmbedLinks + discordgo.PermissionAttachFiles +
		discordgo.PermissionReadMessageHistory + discordgo.PermissionUseApplicationCommands +
		discordgo.PermissionSendMessagesInThreads)
	if sum != want {
		t.Errorf("sum %d, want %d", sum, want)
	}

	for _, p := range []int64{
		discordgo.PermissionManageChannels, discordgo.PermissionManageThreads,
		discordgo.PermissionAdministrator, discordgo.PermissionManageMessages,
	} {
		if b.Permissions&p != 0 {
			t.Errorf("the invite has permission %d", p)
		}
	}

	got := b.InviteURL("123")
	if got != "https://discord.com/oauth2/authorize?client_id=123&scope=bot+applications.commands&permissions=277025508352" {
		t.Errorf("invite %q", got)
	}
}
