package assessments

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
)

const (
	// maxImages is the most attachments of one Discord message.
	maxImages = 10
	// maxImage bounds one card image.
	maxImage = 8 << 20
)

// follow adds the followers to a post, so that it shows in their channel
// lists. A follower who is not in the server cannot join: Discord refuses,
// and the post goes on without them. It reports false when an add failed for a
// reason that may pass (a rate limit, a 5xx answer or a network failure): the
// caller tries again on a later run. The failure is logged once for each post.
func (p *Poster) follow(threadID string, followers []string) bool {
	ok := true

	for _, id := range followers {
		err := p.Discord.ThreadMemberAdd(threadID, id, retryOn)
		if err == nil {
			continue
		}

		var re *discordgo.RESTError
		if errors.As(err, &re) && re.Response != nil && re.Response.StatusCode < 500 {
			p.Log.Debug("add a follower to a post", "thread", threadID, "user", id, "error", err)

			continue
		}

		ok = false

		if !p.followWarned[threadID] {
			if p.followWarned == nil {
				p.followWarned = map[string]bool{}
			}

			p.followWarned[threadID] = true

			p.Log.Warn("add a follower to a post", "thread", threadID, "user", id, "error", err)
		}
	}

	return ok
}

// active returns the IDs of the threads of a server that are not archived.
// It returns nil when Discord does not answer, so that no post opens again
// by mistake.
func (p *Poster) active(guildID string) map[string]bool {
	list, err := p.Discord.GuildThreadsActive(guildID, noRetry)
	if err != nil {
		p.Log.Warn("list the active threads", "guild", guildID, "error", err)

		return nil
	}

	if p.parents == nil {
		p.parents = map[string]string{}
	}

	out := make(map[string]bool, len(list.Threads))
	for _, th := range list.Threads {
		out[th.ID] = true
		p.parents[th.ID] = th.ParentID
	}

	return out
}

// wake opens a post again that Discord archived after a week without a
// message. An archived post leaves the channel lists of its followers.
func (p *Poster) wake(threadID string, active map[string]bool) error {
	if active == nil || active[threadID] {
		return nil
	}

	no := false
	if _, err := p.Discord.ChannelEditComplex(threadID,
		&discordgo.ChannelEdit{Archived: &no}, noRetry); err != nil {
		return fmt.Errorf("open an archived post: %w", err)
	}

	return nil
}

// cardFiles downloads the card images of a ruling, at most maxImages. An
// image that fails to load is left out. A 404 or 410 answer is final: the
// image is gone. Any other failure is transient: the caller must not
// replace the images that the message has with fewer, and tries again later.
func (p *Poster) cardFiles(ctx context.Context, it Item) (files []*discordgo.File, transient bool) {
	urls := it.Images
	if len(urls) > maxImages {
		urls = urls[:maxImages]
	}

	files = make([]*discordgo.File, 0, len(urls))

	for i, u := range urls {
		f, err := p.cardFile(ctx, u)
		if err != nil {
			p.Log.Warn("load a card image", "url", u, "error", err)

			if !imageGone(err) {
				transient = true
			}

			continue
		}

		// Discord needs a unique name for each attachment.
		f.Name = strconv.Itoa(i+1) + "-" + safeName(f.Name)
		files = append(files, f)
	}

	return files, transient
}

// imageStatusError is an answer of the image server that is not 200.
type imageStatusError struct{ code int }

func (e *imageStatusError) Error() string { return fmt.Sprintf("get the image: status %d", e.code) }

// imageGone reports a 404 or 410 answer: the image does not come back. Any other
// failure, such as a 429 or a 408, may pass.
func imageGone(err error) bool {
	var se *imageStatusError

	return errors.As(err, &se) && (se.code == http.StatusNotFound || se.code == http.StatusGone)
}

func (p *Poster) cardFile(ctx context.Context, url string) (*discordgo.File, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("make the image request: %w", err)
	}

	resp, err := p.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("get the image: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, &imageStatusError{code: resp.StatusCode}
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImage))
	if err != nil {
		return nil, fmt.Errorf("read the image: %w", err)
	}

	name := path.Base(strings.SplitN(url, "?", 2)[0])

	return &discordgo.File{
		Name:        name,
		ContentType: resp.Header.Get("Content-Type"),
		Reader:      bytes.NewReader(data),
	}, nil
}

// keep lists the new files of a message edit as the attachments to keep, so
// that the edit replaces the old card images.
func keep(files []*discordgo.File) *[]*discordgo.MessageAttachment {
	out := make([]*discordgo.MessageAttachment, 0, len(files))
	for i := range files {
		out = append(out, &discordgo.MessageAttachment{ID: strconv.Itoa(i)})
	}

	return &out
}

func (p *Poster) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}

	return http.DefaultClient
}

// safeName keeps the letters, digits, dots, dashes and underscores of a file
// name, so that Discord does not change it and attachment://name finds it.
func safeName(name string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '.',
			r == '-',
			r == '_':
			return r
		}

		return '_'
	}, name)
}
