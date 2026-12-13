package commands

import (
	"testing"

	"github.com/bwmarrin/discordgo"
)

type fakeSession struct {
	have   []*discordgo.ApplicationCommand
	writes int
}

func (f *fakeSession) ApplicationCommands(
	string,
	string,
	...discordgo.RequestOption,
) ([]*discordgo.ApplicationCommand, error) {
	return f.have, nil
}

func (f *fakeSession) ApplicationCommandBulkOverwrite(
	_, _ string,
	cmds []*discordgo.ApplicationCommand,
	_ ...discordgo.RequestOption,
) ([]*discordgo.ApplicationCommand, error) {
	f.writes++
	f.have = cmds

	return cmds, nil
}

func TestRegisterOnlyOnChange(t *testing.T) {
	s := &fakeSession{}

	changed, err := Register(s, "app", KeyForge())
	if err != nil || !changed || s.writes != 1 {
		t.Fatalf("first: changed=%v err=%v writes=%d", changed, err, s.writes)
	}

	changed, err = Register(s, "app", KeyForge())
	if err != nil || changed || s.writes != 1 {
		t.Fatalf("second: changed=%v err=%v writes=%d", changed, err, s.writes)
	}
}
