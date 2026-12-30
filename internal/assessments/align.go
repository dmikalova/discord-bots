package assessments

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

// imageRetry is the wait after a card image that failed for a reason that may
// pass (a 5xx answer or a network failure). A dead image server must not make
// an edit of the first message each run.
const imageRetry = time.Hour

// partialMark ends the body part of the digest of a post whose images are
// partial: the text is written and the images wait for imageRetry.
const partialMark = "~"

// aligner brings one existing post in step with a ruling.
type aligner struct {
	p         *Poster
	files     []*discordgo.File // the card images that loaded
	transient bool              // an image failed for a reason that may pass
	noTags    bool              // the thread is in another forum: its tag IDs do not apply
	deferred  bool              // the body waits for the image retry
	layout    layout            // the layout of the first message
	wanted    layout            // the layout that the digest wants
	guildID   string
	post      store.Post
	it        Item
	followers []string
	archived  bool
	th        string
	ids       []string
	want      [parts]string
	have      [parts]string

	// What differs from the post.
	old, renaming, tags, body, diff, follow, pin, note bool

	// live is true for a post that stays open and waits for a review.
	live bool
	// complete is false while a rename waits. unarchived is true once the
	// bot opened the archived post for its edits.
	complete, unarchived bool
	// rearchive is true when finish archives an opened post again.
	rearchive bool
	// touched is true once the aligner made a call to Discord.
	touched bool
}

// alignResult is the post after align, whether it is in the new layout in
// full, and whether align made a call to Discord.
type alignResult struct {
	Post     store.Post
	Complete bool
	Touched  bool
}

// align brings an existing post in step with a ruling: the title, the tags,
// the first message, the diff message, the followers, the pin and the note of
// a new revision. It writes only what differs from the digest of the post, so
// that an unchanged post costs no call. An archived post is opened for the
// edits and archived again, never locked. It saves the progress, also when a
// call fails. Complete is false while a rename waits.
func (p *Poster) align(
	ctx context.Context, guildID string, tags map[string]string, post store.Post, it Item,
	followers []string, archived bool,
) (alignResult, error) {
	return p.alignWith(ctx, guildID, tags, post, it, followers, archived, archived)
}

// alignWith is align for a post that may stay open after the edits: rearchive
// says whether it archives an opened post again.
func (p *Poster) alignWith(
	ctx context.Context, guildID string, tags map[string]string, post store.Post, it Item,
	followers []string, archived, rearchive bool,
) (alignResult, error) {
	a := &aligner{
		p: p, guildID: guildID, post: post, it: it, followers: followers, archived: archived,
		rearchive: rearchive,
		th:        post.ThreadID, ids: tagIDs(tags, Tags(it)),
	}

	a.have = digestOf(post)
	a.layout = layoutOf(a.have[partBody])
	a.wanted = a.layout

	// A classic post of a ruling that is open gets one try to convert it. One of
	// a ruling that ended waits for an edit that it needs anyway.
	if a.layout == layoutClassic && it.Outcome == "" {
		a.wanted = layoutV2
	}

	a.want = wantDigest(it, a.ids, followers, a.wanted)

	if tags == nil {
		// The tags of another forum: leave the tags of the thread alone.
		a.noTags, a.want[partTags] = true, a.have[partTags]
	}
	a.plan()
	a.load(ctx)

	if !a.due() {
		return alignResult{Post: post, Complete: a.complete}, nil
	}

	return a.finish(ctx, a.run(ctx))
}

// plan finds what differs between the post and the ruling.
func (a *aligner) plan() {
	ended := a.it.Outcome != ""
	// A post that an edit leaves open is alive, also when it was archived.
	a.live = !ended && (!a.archived || !a.rearchive)

	// A close note of an earlier close does not hold any more.
	if a.live && strings.HasPrefix(a.post.NoteID, closedMark) {
		a.post.NoteID = ""
	}
	partial := a.have[partBody] == a.want[partBody]+partialMark

	a.old = needsRewrite(a.post)
	a.complete = a.have[partTitle] == a.want[partTitle]
	a.renaming = !a.complete && a.p.canRename(a.th)
	a.tags = a.have[partTags] != a.want[partTags]
	a.body = a.have[partBody] != a.want[partBody] && (!partial || a.p.imageDue(a.th)) &&
		!a.p.bodyWaits(a.th)
	a.diff = a.have[partDiff] != a.want[partDiff]
	// Nobody follows, pins or notes a post that ended or sits archived.
	a.follow = a.live && a.have[partFollowers] != a.want[partFollowers]
	a.pin = a.live && !a.post.Pinned && a.p.pinDue(a.th)
	a.note = a.live && a.post.Revision != 0 && a.post.Revision != a.it.Revision

	if !a.live {
		a.have[partFollowers] = a.want[partFollowers]
	}
}

// due reports whether the post needs a write.
func (a *aligner) due() bool {
	forceOpen := a.archived && !a.rearchive

	// An old post waits until its rename can go out: the other steps would
	// open and archive it and use a batch slot on each run for nothing.
	if a.old && !a.renaming && !forceOpen && a.have[partTitle] != a.want[partTitle] {
		return false
	}

	return forceOpen || a.old && !a.deferred || a.renaming || a.tags || a.body || a.diff ||
		a.follow ||
		a.pin ||
		a.note ||
		a.post.Revision != a.it.Revision
}

func (a *aligner) run(ctx context.Context) error {
	for _, step := range []func(context.Context) error{
		a.editThread, a.editBody, a.editDiff, a.addMembers, a.noteRevision,
	} {
		if err := step(ctx); err != nil {
			return err
		}
	}

	// Last, and best effort: a limit on the reactions must not block the rest.
	if a.old {
		a.touched = true

		a.p.dropBotReactions(a.th)
	}

	return nil
}

// editThread opens an archived post, renames it and sets its tags in one
// edit. A rename that Discord would refuse waits for a later run.
func (a *aligner) editThread(context.Context) error {
	patch := &discordgo.ChannelEdit{}

	if a.archived {
		no := false
		patch.Archived, patch.Locked = &no, &no
	}

	if a.renaming {
		patch.Name = Title(a.it)
	}

	if a.tags {
		patch.AppliedTags = &a.ids
	}

	if a.archived || a.renaming || a.tags {
		a.touched = true

		_, err := a.p.Discord.ChannelEditComplex(a.th, patch, noRetry)
		if err != nil {
			return fmt.Errorf("edit the post: %w", a.p.limited(a.th, err))
		}

		a.unarchived = a.archived

		// The thread is open now, so the post is: it holds a place whatever fails.
		if a.unarchived && a.live {
			a.post.Open = true
		}

		if a.renaming {
			a.p.noteRename(a.th)

			a.have[partTitle], a.complete = a.want[partTitle], true
		}

		if a.tags {
			a.have[partTags] = a.want[partTags]
		}
	}

	return nil
}

// editBody writes the first message. A card image that is gone for good (a 4xx
// answer) is left out. When an image fails for a reason that may pass, the
// message keeps the images that it has, and the body part of the digest gets
// partialMark: the next try is after imageRetry, and a new text goes out at
// once.
func (a *aligner) editBody(context.Context) error {
	if !a.body {
		return nil
	}

	files, transient := a.files, a.transient

	// A classic message that the bot did not try yet becomes V2 with this edit,
	// which it needed anyway. A refusal (400) gives the classic edit at once.
	got := a.layout
	if got == layoutClassic {
		got = layoutV2
	}

	a.touched = true

	err := a.sendBody(files, transient, got)
	if a.layout == layoutClassic && refused(err) {
		got = layoutRefused
		err = a.sendBody(files, transient, got)
	}

	if gone(err) {
		// The first message is deleted: there is nothing to write.
		a.have[partBody] = a.want[partBody]

		return nil
	}

	if err != nil {
		return fmt.Errorf("edit the first message: %w", a.p.limited(a.th, err))
	}

	a.have[partBody] = bodyPart(a.it, got)

	if transient {
		a.have[partBody] += partialMark

		a.p.markImages(a.th)
	} else {
		delete(a.p.imageTried, a.th)
	}

	delete(a.p.deferredAt, a.th)

	return nil
}

// sendBody edits the first message in a layout. The gallery of a V2 message
// names the files that it carries, so a V2 edit always sends the files that
// loaded: an image that failed comes with the retry. A classic edit keeps the
// images that the message has when a download failed.
func (a *aligner) sendBody(files []*discordgo.File, transient bool, l layout) error {
	// A refused try sent the readers: each send reads them from the start.
	rewind(files)

	edit := a.bodyEdit(files, l == layoutV2)

	if !transient || l == layoutV2 {
		edit.Files, edit.Attachments = files, keep(files)
	}

	if l == layoutV2 && a.layout == layoutClassic {
		return a.p.convert(edit)
	}

	_, err := a.p.Discord.ChannelMessageEditComplex(edit, noRetry)

	return err
}

// refused reports a 400 answer: Discord does not accept the edit.
func refused(err error) bool {
	var re *discordgo.RESTError

	return errors.As(err, &re) && re.Response != nil &&
		re.Response.StatusCode == http.StatusBadRequest
}

func (a *aligner) editDiff(context.Context) error {
	if !a.diff {
		return nil
	}

	a.touched = true

	id, err := a.p.diffMessage(a.th, a.post.DiffID, DiffBody(a.it))
	a.post.DiffID = id

	if err != nil {
		return fmt.Errorf("write the diff message: %w", a.p.limited(a.th, err))
	}

	a.have[partDiff] = a.want[partDiff]

	return nil
}

func (a *aligner) addMembers(context.Context) error {
	if a.follow {
		a.touched = true

		// A failed add leaves the part as it is: a later run tries again.
		if a.p.follow(a.th, a.followers) {
			a.have[partFollowers] = a.want[partFollowers]
		}
	}

	if a.pin {
		a.touched = true

		a.post.Pinned = a.p.tryPin(a.th)
	}

	return nil
}

func (a *aligner) noteRevision(context.Context) error {
	if !a.note {
		return nil
	}

	a.touched = true

	id, err := a.p.reviseNote(a.guildID, a.th, a.post.NoteID, a.it)
	if err != nil {
		return fmt.Errorf("note the new revision: %w", a.p.limited(a.th, err))
	}

	a.post.NoteID = id

	return nil
}

// finish archives the post again, never locked, and saves the progress. The
// revision and the layout version are saved only when every step worked.
func (a *aligner) finish(ctx context.Context, err error) (alignResult, error) {
	if a.unarchived && a.rearchive {
		yes := true

		a.touched = true

		_, aerr := a.p.Discord.ChannelEditComplex(
			a.th,
			&discordgo.ChannelEdit{Archived: &yes},
			noRetry,
		)
		if aerr != nil {
			err = errors.Join(err, a.p.limited(a.th, fmt.Errorf("archive the post: %w", aerr)))
		}
	}

	post := a.post
	post.Digest = strings.Join(a.have[:], ":")

	if err == nil {
		post.Revision = a.it.Revision

		// The thread opened: it is not locked for the bot any more.
		if strings.HasPrefix(post.NoteID, lockedMark) {
			post.NoteID = ""
		}

		// A post that waits for its body is not migrated yet.
		if a.complete && !a.deferred {
			post.Format = FormatVersion
		}
	}

	if serr := a.p.savePost(ctx, a.guildID, post); serr != nil {
		err = errors.Join(err, serr)
	}

	return alignResult{Post: post, Complete: a.complete && err == nil, Touched: a.touched}, err
}

// bodyEdit is the edit of the first message, without the files. A classic
// message has the text and the button, with the images above the button. A V2
// message has no content: the components carry the text, the button and the
// gallery of the images.
func (a *aligner) bodyEdit(files []*discordgo.File, v2 bool) *discordgo.MessageEdit {
	edit := &discordgo.MessageEdit{Channel: a.th, ID: a.th, AllowedMentions: noMentions()}

	if v2 {
		// A V2 message has no content: the field stays out of the edit.
		comps := componentsV2(a.it, files)
		edit.Components = &comps
		edit.Flags = discordgo.MessageFlagsIsComponentsV2

		return edit
	}

	body, comps := Body(a.it), components(a.it)
	edit.Content, edit.Components = &body, &comps

	return edit
}

// rewind puts the readers of the files at their start.
func rewind(files []*discordgo.File) {
	for _, f := range files {
		if s, ok := f.Reader.(io.Seeker); ok {
			_, _ = s.Seek(0, io.SeekStart)
		}
	}
}

// convertEdit is the edit that turns a classic message into one of Components
// V2. Discord wants the content null: the field is sent, and never left out.
type convertEdit struct {
	Content         *string                           `json:"content"`
	Flags           discordgo.MessageFlags            `json:"flags"`
	Components      *[]discordgo.MessageComponent     `json:"components"`
	AllowedMentions *discordgo.MessageAllowedMentions `json:"allowed_mentions,omitempty"`
	Attachments     *[]*discordgo.MessageAttachment   `json:"attachments,omitempty"`
}

// convert sends the edit that turns the first message into one of V2, with the
// same bucket and options as ChannelMessageEditComplex.
func (p *Poster) convert(m *discordgo.MessageEdit) error {
	payload := convertEdit{
		Flags: discordgo.MessageFlagsIsComponentsV2, Components: m.Components,
		AllowedMentions: m.AllowedMentions, Attachments: m.Attachments,
	}
	endpoint := discordgo.EndpointChannelMessage(m.Channel, m.ID)
	bucket := discordgo.EndpointChannelMessage(m.Channel, "")

	if len(m.Files) == 0 {
		_, err := p.Discord.RequestWithBucketID(
			http.MethodPatch,
			endpoint,
			payload,
			bucket,
			noRetry,
		)

		return err
	}

	contentType, body, err := discordgo.MultipartBodyWithJSON(payload, m.Files)
	if err != nil {
		return fmt.Errorf("encode the edit: %w", err)
	}

	_, err = p.Discord.RequestRaw(http.MethodPatch, endpoint, contentType, body, bucket, 0, noRetry)

	return err
}

// load downloads the card images before anything opens the thread. A V2 edit
// sends the images again: while they do not load, it would drop the ones that
// the message has, so it waits for the hourly retry, one hour at most. A retry
// of a post that already has its text, and fails again, writes nothing.
func (a *aligner) load(ctx context.Context) {
	if a.p.bodyWaits(a.th) && a.have[partBody] != a.want[partBody] {
		a.deferred = true
	}

	if !a.body {
		return
	}

	a.files, a.transient = a.p.cardFiles(ctx, a.it)

	switch {
	case a.transient && a.have[partBody] == a.want[partBody]+partialMark:
		a.p.markImages(a.th)

		a.body = false
	case a.transient && a.layout != layoutRefused && a.p.deferBody(a.th):
		a.body, a.deferred = false, true
	}
}
