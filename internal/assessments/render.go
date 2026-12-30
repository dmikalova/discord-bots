package assessments

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

// The steps of a ruling, as Item.Step gives them.
const (
	stepJudge   = "judge"
	stepEditor  = "editor"
	stepChanges = "changes"
)

// FormatVersion is the version of the post layout. The bot rewrites each post
// of an older version.
const FormatVersion = 2

// FormatFinal marks a post that the bot does not rewrite any more: its thread is
// gone, or Codex does not know its ruling.
const FormatFinal = 3

// lockedMark starts the NoteID of a closed post that a moderator locked, with
// the time of the refusal as unix seconds. The bot has no Manage Threads
// permission to open it, so it tries again once in lockedRetry.
const (
	lockedMark  = "locked:"
	lockedRetry = 24 * time.Hour
)

// needsRewrite reports whether the bot has still to rewrite a post in the
// layout. A post below FormatVersion is old. A closed post of FormatVersion
// that the bot neither wrote nor closed (no title in its digest, no close note)
// is old too: an earlier version of the bot gave it up as locked.
func needsRewrite(post store.Post) bool {
	switch {
	case post.Format >= FormatFinal:
		return false
	case post.Format < FormatVersion:
		return true
	}

	return !post.Open && !strings.HasPrefix(post.NoteID, closedMark) &&
		digestOf(post)[partTitle] == ""
}

// lockedRecently reports whether the bot found the thread of a post locked less
// than lockedRetry ago.
func (p *Poster) lockedRecently(post store.Post) bool {
	secs, ok := strings.CutPrefix(post.NoteID, lockedMark)
	if !ok {
		return false
	}

	unix, err := strconv.ParseInt(secs, 10, 64)

	return err == nil && p.clock().Sub(time.Unix(unix, 0)) < lockedRetry
}

// Limits of the parts of the first message, so that the status line and the
// button always fit.
const (
	maxNote   = 250
	maxAsks   = 3
	maxAsk    = 200
	maxEntry  = 200
	maxSource = 200
)

// kinds are the words of each change of a proposal.
var kinds = map[string]string{
	"new": "New", "edit": "Edit", "delete": "Delete", "withdraw": "Withdraw", "merge": "Merge",
}

// endings are the emoji and the word of the title of an ended post by its
// outcome.
var endings = map[string]struct{ emoji, word string }{
	"published": {"✅", "Published"},
	"merged":    {"✅", "Merged"},
	"deleted":   {"✅", "Deleted"},
	"withdrawn": {"✅", "Withdrawn"},
	"cancelled": {"🗑️", "Cancelled"},
}

// The forum tags of the posts.
const (
	tagOneApproval  = "1 approval"
	tagChangesAsked = "Changes asked"
	tagPublished    = "Published"
	tagCancelled    = "Cancelled"
)

// TagNames are the tags that the forum needs.
var TagNames = []string{
	"New", "Edit", "Delete", "Withdraw", "Merge",
	tagOneApproval, tagChangesAsked, tagPublished, tagCancelled,
}

func kind(it Item) string {
	if k, ok := kinds[it.Change]; ok {
		return k
	}

	return "Ruling"
}

// entry is the title of the entry that the ruling is about.
func entry(it Item) string {
	switch {
	case it.Title != "":
		return it.Title
	case len(it.Cards) > 0:
		return strings.Join(it.Cards, ", ")
	}

	return "Ruling"
}

// Title is the post title: "<emoji> <Kind>: <title>" while the ruling
// waits, and "<emoji> <Outcome>: <title>" once it ended.
func Title(it Item) string {
	var prefix string

	if e, ok := endings[it.Outcome]; ok {
		prefix = e.emoji + " " + e.word + ": "
	} else {
		emoji := "✏️"

		switch {
		case it.Step == stepChanges:
			emoji = "↩️"
		case it.Approvals > 0:
			emoji = "☑️"
		case it.Change == "merge":
			emoji = "🔀"
		}

		prefix = emoji + " " + kind(it) + ": "
	}

	return cutRunes(prefix+entry(it), maxTitle)
}

// Tags are the forum tags of a post: the kind and the state.
func Tags(it Item) []string {
	var out []string

	if k, ok := kinds[it.Change]; ok {
		out = append(out, k)
	}

	switch {
	case it.Outcome == "cancelled":
		out = append(out, tagCancelled)
	case endings[it.Outcome].word != "":
		out = append(out, tagPublished)
	case it.Step == stepChanges:
		out = append(out, tagChangesAsked)
	case it.Approvals > 0:
		out = append(out, tagOneApproval)
	}

	return out
}

// statusLine is the first line of a post: the approvals as dots, the step,
// the revisions and the judges who approved.
func statusLine(it Item) string {
	var b strings.Builder

	b.WriteString("Status: ")

	if it.Needed > 0 {
		done := min(max(it.Approvals, 0), it.Needed)
		b.WriteString(strings.Repeat("●", done) + strings.Repeat("○", it.Needed-done) + " ")
	}

	switch {
	case it.Step == stepChanges:
		b.WriteString("**↩️ Changes asked**")
	case it.Step == stepEditor:
		b.WriteString("**Waits for an editor to publish it**")
	case it.Needed == 1:
		fmt.Fprintf(&b, "**%d of 1 approval**", it.Approvals)
	case it.Needed > 1:
		fmt.Fprintf(&b, "**%d of %d approvals**", it.Approvals, it.Needed)
	default:
		fmt.Fprintf(&b, "**%d approvals**", it.Approvals)
	}

	if it.Revisions > 1 {
		fmt.Fprintf(&b, " · %d revisions", it.Revisions)
	}

	if len(it.Approvers) > 0 {
		b.WriteString(" · approved by " + strings.Join(it.Approvers, ", "))
	}

	return b.String()
}

// head is the status line, the open note, the asks for changes and the
// similar record.
func head(it Item) string {
	lines := []string{statusLine(it)}

	if note := strings.TrimSpace(it.Note); note != "" {
		note = quote(cut(note, maxNote))
		if it.NoteAuthor != "" {
			note = "> **" + it.NoteAuthor + ":** " + strings.TrimPrefix(note, "> ")
		}

		lines = append(lines, note)
	}

	for _, a := range it.Asks[:min(len(it.Asks), maxAsks)] {
		line := "⚠️ **" + a.Name + " asked for changes:**"
		if note := oneLine(a.Note); note != "" {
			line += " " + cut(note, maxAsk)
		}

		lines = append(lines, line)
	}

	if it.Similar > 0 {
		line := fmt.Sprintf("Another record has %d%% the same words", it.Similar)
		if it.SimilarURL != "" {
			line += ": <" + it.SimilarURL + ">"
		}

		lines = append(lines, line)
	}

	return strings.Join(lines, "\n")
}

// Body is the first message of a post, within the Discord limit. A long
// ruling text is cut, never the status line.
func Body(it Item) string {
	meta := []string{}

	switch {
	case it.StatusLabel != "" && it.Label != "":
		meta = append(meta, "**"+it.StatusLabel+"** · "+it.Label)
	case it.StatusLabel != "":
		meta = append(meta, "**"+it.StatusLabel+"**")
	case it.Label != "":
		meta = append(meta, it.Label)
	}

	meta = append(meta, "**"+cut(entry(it), maxEntry)+"**")

	if it.OriginalURL != "" {
		meta = append(meta, "Original: <"+it.OriginalURL+">")
	}

	text := it.Answer
	if it.Question != "" {
		text = "**Q:** " + it.Question + "\n**A:** " + it.Answer
	}

	tail := ""

	if it.Source != "" {
		tail = "\nSource: " + cut(it.Source, maxSource)
		if it.SourceURL != "" {
			tail += " <" + it.SourceURL + ">"
		}
	}

	top := head(it) + "\n\n" + strings.Join(meta, "\n") + "\n"
	room := maxMessage - len(top) - len(tail)

	switch {
	case room <= 0:
		text = ""
	default:
		text = cut(text, room)
	}

	return cut(top+text+tail, maxMessage)
}

// ButtonLabel is the text of the link button of the first message.
const ButtonLabel = "Open the review page"

// components are the components of the first message: a link button to the
// review page.
func components(it Item) []discordgo.MessageComponent {
	if it.URL == "" {
		return []discordgo.MessageComponent{}
	}

	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: ButtonLabel, Style: discordgo.LinkButton, URL: it.URL},
		}},
	}
}

// DiffBody is the second message of a post that has a diff: the word changes
// from the published text. It is "" for a ruling with no changes.
func DiffBody(it Item) string {
	d := diffText(it)
	if d == "" {
		return ""
	}

	return cut("**Changes from the published text**\n"+d, maxMessage)
}

// Revised is the note of a new revision in a post: a link to the first
// message, which shows it.
func Revised(it Item, link string) string {
	by := ""
	if it.Author != "" {
		by = " by " + it.Author
	}

	return cut(fmt.Sprintf("[Revision %d%s is up.](<%s>)", it.Revision, by, link), maxMessage)
}

// closeNotes are the last messages of a post by the outcome of its ruling.
var closeNotes = map[string]string{
	"published": "This ruling has been published.",
	"merged":    "This ruling has been merged into the original.",
	"withdrawn": "This ruling has been withdrawn.",
	"deleted":   "This ruling has been deleted.",
	"cancelled": "This proposal was cancelled.",
	"duplicate": "This ruling is a duplicate of another ruling. The post is closed.",
}

// CloseNote is the last message of a post whose ruling ended with the
// outcome.
func CloseNote(outcome string) string {
	if n, ok := closeNotes[outcome]; ok {
		return n
	}

	return "This ruling no longer waits for a review. The post is closed."
}

// quote makes each line of s a Discord block quote line.
func quote(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = "> " + l
	}

	return strings.Join(lines, "\n")
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// postLink is the link to the first message of a post.
func postLink(guildID, threadID string) string {
	return "https://discord.com/channels/" + guildID + "/" + threadID + "/" + threadID
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))

	return hex.EncodeToString(sum[:8])
}

// diffText writes the word changes in Discord markdown: removed words
// struck out and added words underlined.
func diffText(it Item) string {
	var lines []string

	if q := diffLine(it.QuestionDiff); q != "" {
		lines = append(lines, "**Q:** "+q)
	}

	if a := diffLine(it.AnswerDiff); a != "" {
		if len(lines) > 0 {
			a = "**A:** " + a
		}

		lines = append(lines, a)
	}

	return strings.Join(lines, "\n")
}

func diffLine(parts []DiffPart) string {
	changed := false

	var b strings.Builder

	for _, p := range parts {
		text := markdownEscaper.Replace(p.Text)
		lead := text[:len(text)-len(strings.TrimLeft(text, " "))]
		trail := text[len(strings.TrimRight(text, " ")):]
		core := strings.TrimSpace(text)

		switch {
		case core == "":
			b.WriteString(text)
		case p.Op == "-":
			changed = true

			b.WriteString(lead + "~~" + core + "~~" + trail)
		case p.Op == "+":
			changed = true

			b.WriteString(lead + "__" + core + "__" + trail)
		default:
			b.WriteString(text)
		}
	}

	if !changed {
		return ""
	}

	return b.String()
}

// markdownEscaper keeps the marks of Discord markdown in a text as text.
var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, ">", `\>`,
)

// cut shortens s to at most n bytes on a rune boundary, with an ellipsis.
func cut(s string, n int) string {
	const dots = "…"

	if len(s) <= n {
		return s
	}

	if n <= len(dots) {
		return ""
	}

	s = s[:n-len(dots)]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}

	return s + dots
}

// cutRunes shortens s to at most n characters, with an ellipsis. Discord
// counts characters in a thread title.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}

	return string([]rune(s)[:n-1]) + "…"
}

func noMentions() *discordgo.MessageAllowedMentions {
	return &discordgo.MessageAllowedMentions{}
}
