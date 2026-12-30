package assessments

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/dmikalova/discord-bots/internal/store"
)

// aligner brings one existing post in step with a ruling.
type aligner struct {
	p         *Poster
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

	// complete is false while a rename waits. unarchived is true once the
	// bot opened the archived post for its edits.
	complete, unarchived bool
	// rearchive is true when finish archives an opened post again. stale is
	// true when the body waits for a card image that failed to load.
	rearchive, stale bool
}

// align brings an existing post in step with a ruling: the title, the tags,
// the first message, the diff message, the followers, the pin and the note of
// a new revision. It writes only what differs from the digest of the post, so
// that an unchanged post costs no call. An archived post is opened for the
// edits and archived again, never locked. It saves the progress, also when a
// call fails. complete is false while a rename waits.
func (p *Poster) align(
	ctx context.Context, guildID string, tags map[string]string, post store.Post, it Item,
	followers []string, archived bool,
) (store.Post, bool, error) {
	return p.alignWith(ctx, guildID, tags, post, it, followers, archived, archived)
}

// alignWith is align for a post that may stay open after the edits: rearchive
// says whether it archives an opened post again.
func (p *Poster) alignWith(
	ctx context.Context, guildID string, tags map[string]string, post store.Post, it Item,
	followers []string, archived, rearchive bool,
) (store.Post, bool, error) {
	a := &aligner{
		p: p, guildID: guildID, post: post, it: it, followers: followers, archived: archived,
		rearchive: rearchive,
		th:        post.ThreadID, ids: tagIDs(tags, Tags(it)),
	}

	a.want = wantDigest(it, a.ids, followers)
	a.have = digestOf(post)
	a.plan()

	if !a.due() {
		return post, a.complete, nil
	}

	return a.finish(ctx, a.run(ctx))
}

// plan finds what differs between the post and the ruling.
func (a *aligner) plan() {
	ended := a.it.Outcome != ""
	live := !a.archived && !ended

	a.old = a.post.Format < FormatVersion
	a.complete = a.have[partTitle] == a.want[partTitle]
	a.renaming = !a.complete && a.p.canRename(a.th)
	a.tags = a.have[partTags] != a.want[partTags]
	a.body = a.have[partBody] != a.want[partBody]
	a.diff = a.have[partDiff] != a.want[partDiff]
	// Nobody follows, pins or notes a post that ended or sits archived.
	a.follow = live && a.have[partFollowers] != a.want[partFollowers]
	a.pin = live && !a.post.Pinned && a.p.pinDue(a.th)
	a.note = live && a.post.Revision != 0 && a.post.Revision != a.it.Revision

	if !live {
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

	return forceOpen || a.old || a.renaming || a.tags || a.body || a.diff || a.follow || a.pin ||
		a.note || a.post.Revision != a.it.Revision
}

func (a *aligner) run(ctx context.Context) error {
	for _, step := range []func(context.Context) error{
		a.editThread, a.editBody, a.editDiff, a.addMembers, a.noteRevision,
	} {
		if err := step(ctx); err != nil {
			return err
		}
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
		_, err := a.p.Discord.ChannelEditComplex(a.th, patch, noRetry)
		if err != nil {
			return fmt.Errorf("edit the post: %w", a.p.limited(a.th, err))
		}

		a.unarchived = a.archived

		if a.renaming {
			a.p.noteRename(a.th)

			a.have[partTitle], a.complete = a.want[partTitle], true
		}

		if a.tags {
			a.have[partTags] = a.want[partTags]
		}
	}

	if a.old {
		if err := a.p.dropBotReactions(a.th); err != nil {
			return err
		}
	}

	return nil
}

func (a *aligner) editBody(ctx context.Context) error {
	if !a.body {
		return nil
	}

	files, imagesOK := a.p.cardFiles(ctx, a.it)
	body, comps := Body(a.it), components(a.it)

	edit := &discordgo.MessageEdit{
		Channel: a.th, ID: a.th, Content: &body, Components: &comps, AllowedMentions: noMentions(),
	}

	// A failed image keeps the images that the message has, and the body stays
	// stale so that a later run loads them again.
	if imagesOK {
		edit.Files, edit.Attachments = files, keep(files)
	}

	_, err := a.p.Discord.ChannelMessageEditComplex(edit, noRetry)
	if err != nil {
		return fmt.Errorf("edit the first message: %w", a.p.limited(a.th, err))
	}

	if imagesOK {
		a.have[partBody] = a.want[partBody]
	} else {
		a.stale = true
	}

	return nil
}

func (a *aligner) editDiff(context.Context) error {
	if !a.diff {
		return nil
	}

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
		a.p.follow(a.th, a.followers)

		a.have[partFollowers] = a.want[partFollowers]
	}

	if a.pin {
		a.post.Pinned = a.p.tryPin(a.th)
	}

	return nil
}

func (a *aligner) noteRevision(context.Context) error {
	if !a.note {
		return nil
	}

	id, err := a.p.reviseNote(a.guildID, a.th, a.post.NoteID, a.it)
	if err != nil {
		return fmt.Errorf("note the new revision: %w", a.p.limited(a.th, err))
	}

	a.post.NoteID = id

	return nil
}

// finish archives the post again, never locked, and saves the progress. The
// revision and the layout version are saved only when every step worked.
func (a *aligner) finish(ctx context.Context, err error) (store.Post, bool, error) {
	if a.unarchived && a.rearchive {
		yes := true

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

		if a.complete && !a.stale {
			post.Format = FormatVersion
		}
	}

	if serr := a.p.savePost(ctx, a.guildID, post); serr != nil {
		err = errors.Join(err, serr)
	}

	return post, a.complete && !a.stale && err == nil, err
}
