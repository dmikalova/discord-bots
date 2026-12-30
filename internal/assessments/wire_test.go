package assessments

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// drain reads the files as a request does, so that a second send of the same
// readers sends nothing.
func (f *fakeDiscord) drain(files []*discordgo.File) {
	for _, file := range files {
		data, _ := io.ReadAll(file.Reader)
		f.sizes = append(f.sizes, len(data))
	}
}

func (f *fakeDiscord) RequestWithBucketID(
	_, url string, data any, _ string, _ ...discordgo.RequestOption,
) ([]byte, error) {
	payload, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}

	return nil, f.rawEdit(url, payload, nil)
}

func (f *fakeDiscord) RequestRaw(
	_, url, contentType string, b []byte, _ string, _ int, _ ...discordgo.RequestOption,
) ([]byte, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, err
	}

	var (
		payload []byte
		files   []*discordgo.File
	)

	r := multipart.NewReader(bytes.NewReader(b), params["boundary"])

	for {
		part, err := r.NextPart()
		if err == io.EOF {
			break
		}

		if err != nil {
			return nil, err
		}

		data, _ := io.ReadAll(part)
		if part.FormName() == "payload_json" {
			payload = data

			continue
		}

		f.sizes = append(f.sizes, len(data))
		files = append(files, &discordgo.File{Name: part.FileName(), Reader: bytes.NewReader(data)})
	}

	return nil, f.rawEdit(url, payload, files)
}

// rawEdit records an edit that came as JSON, as an edit of the first message.
func (f *fakeDiscord) rawEdit(url string, payload []byte, files []*discordgo.File) error {
	f.wires = append(f.wires, string(payload))

	_, tail, _ := strings.Cut(url, "/channels/")
	ch, id, _ := strings.Cut(strings.ReplaceAll(tail, "/messages/", "/"), "/")

	if err := f.bodyErr[ch]; err != nil {
		return err
	}

	if err := f.msgErr[ch+"/"+id]; err != nil {
		return err
	}

	var w struct {
		Flags           discordgo.MessageFlags            `json:"flags"`
		Components      []json.RawMessage                 `json:"components"`
		Attachments     []json.RawMessage                 `json:"attachments"`
		AllowedMentions *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
	}

	if err := json.Unmarshal(payload, &w); err != nil {
		return err
	}

	if w.Flags&discordgo.MessageFlagsIsComponentsV2 != 0 {
		f.v2Tries++

		if f.v2Err != nil {
			return f.v2Err
		}
	}

	f.calls++

	m := &discordgo.MessageEdit{
		Channel: ch, ID: id, Flags: w.Flags, Files: files, AllowedMentions: w.AllowedMentions,
	}

	comps, err := decodeComponents(w.Components)
	if err != nil {
		return err
	}

	m.Components = &comps

	if w.Attachments != nil {
		atts := make([]*discordgo.MessageAttachment, len(w.Attachments))
		for i := range atts {
			atts[i] = &discordgo.MessageAttachment{}
		}

		m.Attachments = &atts
	}

	f.bodies = append(f.bodies, ch+"/"+id+" "+strings.SplitN(editText(m), "\n", 2)[0])
	f.edited = append(f.edited, m)
	f.recordFiles(ch, files)

	return nil
}

// decodeComponents reads components from their JSON, into the types that the
// tests look at. A container keeps its components.
func decodeComponents(raws []json.RawMessage) ([]discordgo.MessageComponent, error) {
	comps := []discordgo.MessageComponent{}

	for _, raw := range raws {
		var c struct {
			Type       int               `json:"type"`
			Content    string            `json:"content"`
			Accent     *int              `json:"accent_color"`
			Components []json.RawMessage `json:"components"`
		}

		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}

		switch c.Type {
		case int(discordgo.TextDisplayComponent):
			comps = append(comps, discordgo.TextDisplay{Content: c.Content})
		case int(discordgo.ActionsRowComponent):
			comps = append(comps, discordgo.ActionsRow{})
		case int(discordgo.MediaGalleryComponent):
			comps = append(comps, discordgo.MediaGallery{})
		case int(discordgo.ContainerComponent):
			inner, err := decodeComponents(c.Components)
			if err != nil {
				return nil, err
			}

			comps = append(comps, discordgo.Container{AccentColor: c.Accent, Components: inner})
		default:
			return nil, fmt.Errorf("component type %d", c.Type)
		}
	}

	return comps, nil
}
