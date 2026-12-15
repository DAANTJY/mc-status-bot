package discord

import (
	"bytes"
	"sort"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// Message is one Discord message: optional text, cards (embeds) and the files the cards
// reference, such as server icons ("attachment://java.png").
type Message struct {
	Content string
	Embeds  []*discordgo.MessageEmbed
	Icons   map[string][]byte // file name -> PNG
}

// Files returns fresh readers for every request (a reader can only be sent once), sorted by name.
func (m Message) Files() []*discordgo.File {
	names := make([]string, 0, len(m.Icons))
	for name := range m.Icons {
		names = append(names, name)
	}
	sort.Strings(names)
	files := make([]*discordgo.File, len(names))
	for i, name := range names {
		files[i] = &discordgo.File{Name: name, ContentType: "image/png", Reader: bytes.NewReader(m.Icons[name])}
	}
	return files
}

// Attachments lists the uploaded files by index. On an edit this keeps exactly the new icons
// and drops the old ones, so attachments never pile up.
func attachmentsFor(files []*discordgo.File) []*discordgo.MessageAttachment {
	out := make([]*discordgo.MessageAttachment, len(files))
	for i, f := range files {
		out[i] = &discordgo.MessageAttachment{ID: strconv.Itoa(i), Filename: f.Name}
	}
	return out
}

// Text flattens the message for logs and tests.
func (m Message) Text() string {
	parts := []string{m.Content}
	for _, e := range m.Embeds {
		parts = append(parts, e.Title, e.Description)
		for _, f := range e.Fields {
			parts = append(parts, f.Name, f.Value)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func textMessage(s string) Message { return Message{Content: s} }

// withoutIcons drops the server icons and the thumbnails that point to them.
func (m Message) withoutIcons() Message {
	out := Message{Content: m.Content}
	for _, e := range m.Embeds {
		cp := *e
		cp.Thumbnail = nil
		out.Embeds = append(out.Embeds, &cp)
	}
	return out
}
