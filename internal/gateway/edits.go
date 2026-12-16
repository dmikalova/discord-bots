package gateway

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	// editWindow is how long the bot follows the edits of a message. The
	// tracker is in memory, so a restart forgets the messages.
	editWindow = time.Hour
	// maxTracked bounds the tracker in a busy hour.
	maxTracked = 20000
	// missLife is the default life of a reply with only misses.
	missLife = 30 * time.Second
)

// tracked is one message that the bot saw.
type tracked struct {
	content string
	reply   string
	embeds  bool
	at      time.Time
}

// tracker maps the recent messages to the replies of the bot.
type tracker struct {
	mu sync.Mutex
	m  map[string]*tracked
}

func (b *Bot) replies() *tracker {
	b.once.Do(func() { b.track = &tracker{m: map[string]*tracked{}} })

	return b.track
}

// seen records a new message. It drops old messages first.
func (t *tracker) seen(id, content string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := time.Now()

	if len(t.m) >= maxTracked {
		for k, v := range t.m {
			if now.Sub(v.at) > editWindow {
				delete(t.m, k)
			}
		}
	}

	if len(t.m) < maxTracked {
		t.m[id] = &tracked{content: content, at: now}
	}
}

// get returns a copy of a recent message.
func (t *tracker) get(id string) (tracked, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	v, ok := t.m[id]
	if !ok || time.Since(v.at) > editWindow {
		return tracked{}, false
	}

	return *v, true
}

func (t *tracker) setContent(id, content string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if v, ok := t.m[id]; ok {
		v.content = content
	}
}

func (t *tracker) setReply(id, reply string, embeds bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if v, ok := t.m[id]; ok {
		v.reply, v.embeds = reply, embeds
	}
}

// clearReply forgets the reply of a message if it is still reply.
func (t *tracker) clearReply(id, reply string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	v, ok := t.m[id]
	if !ok || v.reply != reply {
		return false
	}

	v.reply, v.embeds = "", false

	return true
}

// clearIfNoEmbeds forgets the reply if it still has no embeds.
func (t *tracker) clearIfNoEmbeds(id, reply string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	v, ok := t.m[id]
	if !ok || v.reply != reply || v.embeds {
		return false
	}

	v.reply = ""

	return true
}

func (t *tracker) remove(id string) (tracked, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	v, ok := t.m[id]
	delete(t.m, id)

	if !ok {
		return tracked{}, false
	}

	return *v, true
}

// expire deletes a reply with only misses after MissLife, if an edit did
// not give it embeds first.
func (b *Bot) expire(s Sender, channelID, msgID, replyID string, embeds bool) {
	if embeds {
		return
	}

	life := b.MissLife
	if life == 0 {
		life = missLife
	}

	time.AfterFunc(life, func() {
		if !b.replies().clearIfNoEmbeds(msgID, replyID) {
			return
		}

		if err := s.ChannelMessageDelete(channelID, replyID); err != nil {
			b.Log.Warn("delete a miss reply", "error", err)
		}
	})
}

// Update changes the reply to an edited message: it sends, edits or
// deletes the reply so that it matches the new text. It follows only the
// messages of the last hour that the bot saw.
func (b *Bot) Update(ctx context.Context, s Sender, m *discordgo.Message) error {
	t, ok := b.replies().get(m.ID)

	// An embed unfurl also sends an update, with the same text.
	if !ok || m.GuildID == "" || m.Content == "" || m.Content == t.content {
		return nil
	}

	b.replies().setContent(m.ID, m.Content)

	r := b.build(ctx, m)

	switch {
	case t.reply == "" && r.empty():
		return nil
	case t.reply == "":
		return b.send(s, m, r)
	case r.empty():
		return b.dropReply(s, m.ChannelID, m.ID, t.reply)
	}

	content := r.content()

	menu := r.menu
	if menu == nil {
		menu = []discordgo.MessageComponent{}
	}

	edit := discordgo.NewMessageEdit(m.ChannelID, t.reply).SetEmbeds(r.embeds)
	edit.Components = &menu
	edit.Content = &content
	edit.AllowedMentions = &discordgo.MessageAllowedMentions{}

	if _, err := s.ChannelMessageEditComplex(edit); err != nil {
		return fmt.Errorf("edit the reply: %w", err)
	}

	b.replies().setReply(m.ID, t.reply, len(r.embeds) > 0)
	b.expire(s, m.ChannelID, m.ID, t.reply, len(r.embeds) > 0)

	return nil
}

// Delete deletes the reply to a deleted message.
func (b *Bot) Delete(s Sender, channelID, msgID string) error {
	t, ok := b.replies().remove(msgID)
	if !ok || t.reply == "" {
		return nil
	}

	if err := s.ChannelMessageDelete(channelID, t.reply); err != nil {
		return fmt.Errorf("delete the reply: %w", err)
	}

	return nil
}

func (b *Bot) dropReply(s Sender, channelID, msgID, replyID string) error {
	if !b.replies().clearReply(msgID, replyID) {
		return nil
	}

	if err := s.ChannelMessageDelete(channelID, replyID); err != nil {
		return fmt.Errorf("delete the reply: %w", err)
	}

	return nil
}
