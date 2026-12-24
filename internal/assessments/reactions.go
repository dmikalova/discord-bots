package assessments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

// DefaultVerdictURL is the Codex bot API of the verdicts.
const DefaultVerdictURL = "https://codex.keyforge.cards/api/bot/verdict"

// The reactions that give a verdict on the first message of a post.
const (
	EmojiJudge   = "✅"
	EmojiEditor  = "🏁"
	EmojiChanges = "❌"
)

// The steps of a ruling, as Item.Step gives them.
const (
	stepJudge  = "judge"
	stepEditor = "editor"
)

// stepEmojis are the reactions of the bot on a post in a step.
func stepEmojis(step string) []string {
	if step == stepEditor {
		return []string{EmojiEditor, EmojiChanges}
	}

	return []string{EmojiJudge, EmojiChanges}
}

// reactionHelp is the last line of a post: the reactions of the step.
func reactionHelp(step string) string {
	if step == stepEditor {
		return "-# React " + EmojiEditor + " to publish as an editor, " + EmojiChanges +
			" to ask for changes."
	}

	return "-# React " + EmojiJudge + " to approve as a judge, " + EmojiChanges +
		" to ask for changes."
}

// react sets the reactions of the bot on the first message of a post for a
// new step: it removes the reactions of the old step that the new step has
// not, and adds the others. People pile on a reaction that is there. A
// failure leaves the reaction out.
func (p *Poster) react(threadID, from, to string) {
	want := stepEmojis(to)

	if from != "" {
		for _, e := range stepEmojis(from) {
			if slices.Contains(want, e) {
				continue
			}

			if err := p.Discord.MessageReactionRemove(threadID, threadID, e, "@me"); err != nil {
				p.Log.Warn("remove a reaction of the bot", "thread", threadID, "error", err)
			}
		}
	}

	for _, e := range want {
		if err := p.Discord.MessageReactionAdd(threadID, threadID, e); err != nil {
			p.Log.Warn("add a reaction of the bot", "thread", threadID, "error", err)
		}
	}
}

// verdict is a verdict of a reaction, as the Codex bot API takes it.
type verdict struct {
	RulingID  string `json:"ruling_id"`
	Revision  int    `json:"revision"`
	DiscordID string `json:"discord_id"`
	Verdict   string `json:"verdict"`
	Role      string `json:"role"`
	Retract   bool   `json:"retract,omitempty"`
}

// errRefused is a verdict that Codex refused: the user has no account or
// no role for the step, or the ruling moved on.
var errRefused = errors.New("the verdict was refused by Codex")

// React sends the verdict of a reaction to the first message of an open
// post to Codex. A removed reaction takes the verdict back. selfID is the
// user ID of the bot: its own reactions give no verdict. A refused verdict
// loses its reaction, so that the count of a reaction is the count of the
// verdicts. The removal needs the Manage Messages permission.
func (p *Poster) React(
	ctx context.Context, selfID string, r *discordgo.MessageReaction, removed bool,
) {
	if r.UserID == selfID || r.MessageID != r.ChannelID {
		return
	}

	key := r.ChannelID + " " + r.Emoji.Name + " " + r.UserID
	if removed && p.takeDropped(key) {
		return
	}

	v := verdict{DiscordID: r.UserID, Verdict: "approve", Retract: removed}

	switch r.Emoji.Name {
	case EmojiJudge:
		v.Role = stepJudge
	case EmojiEditor:
		v.Role = stepEditor
	case EmojiChanges:
		v.Verdict = "changes"
	default:
		return
	}

	_, post, err := p.Store.PostByThread(ctx, r.ChannelID)
	if errors.Is(err, store.ErrNoPost) {
		return
	}

	if err != nil {
		p.Log.Warn("find the post of a reaction", "error", err)

		return
	}

	if !post.Open {
		return
	}

	v.RulingID, v.Revision = post.RulingID, post.Revision
	if v.Role == "" {
		v.Role = post.Step
	}

	err = p.sendVerdict(ctx, v)

	switch {
	case errors.Is(err, errRefused) && removed:
		// The verdict was not there, so nothing changes.
	case errors.Is(err, errRefused):
		p.drop(key)

		if err := p.Discord.MessageReactionRemove(
			r.ChannelID, r.MessageID, r.Emoji.Name, r.UserID,
		); err != nil {
			p.takeDropped(key)
			p.Log.Warn("remove a refused reaction", "thread", r.ChannelID, "error", err)
		}
	case err != nil:
		p.Log.Warn("send the verdict of a reaction", "error", err)
	}
}

// drop marks a reaction that the bot removes.
func (p *Poster) drop(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.dropped == nil {
		p.dropped = map[string]bool{}
	}

	p.dropped[key] = true
}

// takeDropped reports whether the bot removed the reaction, and forgets it.
func (p *Poster) takeDropped(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.dropped[key] {
		return false
	}

	delete(p.dropped, key)

	return true
}

func (p *Poster) sendVerdict(ctx context.Context, v verdict) error {
	url := p.VerdictURL
	if url == "" {
		url = DefaultVerdictURL
	}

	body, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("write the verdict: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("make the verdict request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+p.Secret)
	req.Header.Set("Content-Type", "application/json")

	c := p.HTTP
	if c == nil {
		c = http.DefaultClient
	}

	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("send the verdict: %w", err)
	}

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))

	if err := resp.Body.Close(); err != nil {
		return fmt.Errorf("close the verdict answer: %w", err)
	}

	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusConflict, http.StatusNotFound:
		return errRefused
	default:
		return fmt.Errorf("send the verdict: status %d", resp.StatusCode)
	}
}

// reactionEmoji is the reaction of a verdict that holds.
func reactionEmoji(r Reaction) string {
	switch {
	case r.Verdict == "changes":
		return EmojiChanges
	case r.Role == stepEditor:
		return EmojiEditor
	}

	return EmojiJudge
}

// maxReactionPage is the most users that one list of a reaction gives.
const maxReactionPage = 100

// prune removes the reactions of people on the first message of a post that
// no verdict holds: the verdict went with an edit on the site, or its
// author took it back there. exact is false for a post from before Codex
// reported the reactions: then an approval stays while the ruling has any,
// and the others go, since an editor verdict or a request for changes ends
// the wait. The removal events take back nothing.
func (p *Poster) prune(threadID string, it Item, exact bool) {
	holds := map[string]bool{}
	for _, r := range it.Reactions {
		holds[reactionEmoji(r)+" "+r.DiscordID] = true
	}

	for _, e := range []string{EmojiJudge, EmojiEditor, EmojiChanges} {
		if !exact && e == EmojiJudge && it.Approvals > 0 {
			continue
		}

		users, err := p.reactionUsers(threadID, e)
		if err != nil {
			p.Log.Warn("list the reactions of a post", "thread", threadID, "error", err)

			continue
		}

		for _, u := range users {
			if u.Bot || holds[e+" "+u.ID] {
				continue
			}

			key := threadID + " " + e + " " + u.ID
			p.drop(key)

			if err := p.Discord.MessageReactionRemove(threadID, threadID, e, u.ID); err != nil {
				p.takeDropped(key)
				p.Log.Warn("remove a reaction without a verdict", "thread", threadID, "error", err)
			}
		}
	}
}

// reactionUsers lists every user of a reaction on the first message of a
// post, a page at a time.
func (p *Poster) reactionUsers(threadID, emoji string) ([]*discordgo.User, error) {
	var (
		out   []*discordgo.User
		after string
	)

	for {
		page, err := p.Discord.MessageReactions(
			threadID,
			threadID,
			emoji,
			maxReactionPage,
			"",
			after,
		)
		if err != nil {
			return nil, fmt.Errorf("list the reaction %s: %w", emoji, err)
		}

		out = append(out, page...)

		if len(page) < maxReactionPage {
			return out, nil
		}

		after = page[len(page)-1].ID
	}
}
