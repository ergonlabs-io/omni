package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// fileTypes are the extensions a saved file can get. A server's word for a type
// only ever picks from this list, so it can't name a file.
var fileTypes = map[string]string{
	"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp",
	"audio/wav": ".wav", "audio/mpeg": ".mp3", "audio/ogg": ".ogg",
	"application/pdf": ".pdf", "application/json": ".json", "text/plain": ".txt",
}

// maxCallImages is how many images one call can show.
const maxCallImages = 8

// render turns content into what a model can use. Text is kept as it is, a link
// becomes a description of one, an image goes to the model if store is there and
// it can be shown, and anything else goes to a file, with a line saying what it is
// and where. Every block is the server's, and ends up as a tool result.
func (m *Servers) render(blocks []sdk.Content, store *tools.ImageStore) ([]string, []event.Image) {
	return m.renderAs(blocks, store, true)
}

// renderAs is render, where spill says whether an image that can't be shown, a sound
// or a resource's bytes go to a file in the session's output folder. A browser's
// don't: a picture of a page is a capture, and captures stay in the omni home, where
// no command can read them, and no other bytes of a browser's land without a
// download's mark.
func (m *Servers) renderAs(blocks []sdk.Content, store *tools.ImageStore, spill bool) ([]string, []event.Image) {
	var out []string
	var images []event.Image
	for _, block := range blocks {
		switch b := block.(type) {
		case *sdk.TextContent:
			out = append(out, b.Text)
		case *sdk.ImageContent:
			if store != nil && len(images) < maxCallImages {
				if img, err := store.Keep(b.Data); err == nil {
					images = append(images, img)
					out = append(out, fmt.Sprintf("[image, %s, %d bytes, shown below]", img.MediaType, img.Size))
					continue
				}
			}
			if !spill {
				out = append(out, fmt.Sprintf("[image, %d bytes: not shown here, and not saved, as omni keeps a browser's pictures out of the session's folders]", len(b.Data)))
				continue
			}
			out = append(out, m.keep("image", b.MIMEType, b.Data))
		case *sdk.AudioContent:
			if !spill {
				out = append(out, fmt.Sprintf("[audio, %d bytes: not saved, as omni keeps what a browser brings out of the session's folders]", len(b.Data)))
				continue
			}
			out = append(out, m.keep("audio", b.MIMEType, b.Data))
		case *sdk.ResourceLink:
			out = append(out, fmt.Sprintf("[resource link: %s %s %s]", b.URI, b.Name, cut(b.Description, maxDescription)))
		case *sdk.EmbeddedResource:
			// A browser's bytes reach a file only as a download, which omni writes
			// with a download's mark; a file saved here would carry none, and a page
			// doesn't count as a fetch for the documents a session writes.
			if b.Resource != nil && b.Resource.Blob != nil && !spill {
				out = append(out, fmt.Sprintf("[resource %s, %d bytes: not saved, as omni keeps what a browser brings out of the session's folders]", b.Resource.URI, len(b.Resource.Blob)))
				continue
			}
			if b.Resource != nil {
				out = append(out, m.resource(b.Resource))
			}
		default:
			out = append(out, fmt.Sprintf("[%T left out]", block))
		}
	}
	return out, images
}

func (m *Servers) resource(r *sdk.ResourceContents) string {
	if r.Blob != nil {
		return m.keep("resource "+r.URI, r.MIMEType, r.Blob)
	}
	return fmt.Sprintf("[resource %s]\n%s", r.URI, r.Text)
}

// keep saves what a model can't be shown. This says that rather than pretending, and
// leaves it where a person or a command can get at it.
func (m *Servers) keep(what, mime string, data []byte) string {
	kind := cut(strings.ToValidUTF8(mime, ""), 60)
	if m.opts.OutputDir == "" {
		return fmt.Sprintf("[%s, %s, %d bytes: not kept, as this session has nowhere to put it]", what, kind, len(data))
	}
	path, err := save(m.opts.OutputDir, mime, data)
	if err != nil {
		return fmt.Sprintf("[%s, %s, %d bytes: could not be saved: %v]", what, kind, len(data), err)
	}
	return fmt.Sprintf("[%s, %s, %d bytes, saved to %s. It can't be shown here, so its contents aren't here.]", what, kind, len(data), path)
}

func save(dir, mime string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// CreateTemp makes it 0600, and the name is omni's own.
	f, err := os.CreateTemp(dir, "mcp-*"+fileTypes[strings.ToLower(mime)])
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return filepath.Clean(f.Name()), nil
}

// reply is parts of a server's answer as a result, cut to size the way a command's
// output is.
func (m *Servers) reply(parts []string, isError bool) (tools.Result, error) {
	return m.replyIn(parts, isError, m.opts.OutputDir)
}

// replyIn is reply, where what is cut goes to a file in dir, or nowhere if dir is "".
func (m *Servers) replyIn(parts []string, isError bool, dir string) (tools.Result, error) {
	text, total, file, changed := tools.Clip(strings.Join(parts, "\n"), dir, m.opts.Secrets)
	out, err := clip(text, total, file, changed)
	out.IsError = isError
	return out, err
}

// output is a tool call's result. A server is expected to repeat structured content
// as text for clients that want it, and may not, so it is shown as well unless it
// has been.
func (m *Servers) output(res toolResult, store *tools.ImageStore) (tools.Result, error) {
	return m.outputAs(res, store, true)
}

// outputAs is output, with spill as renderAs has it. Without spill, the answer is a
// browser's, so it is a capture: its text and pictures are kept apart from
// the log, and nothing of it goes to the session's output folder, cut or not.
func (m *Servers) outputAs(res toolResult, store *tools.ImageStore, spill bool) (tools.Result, error) {
	if !spill {
		store = store.Captures()
	}
	parts, images := m.renderAs(res.Content, store, spill)
	if res.Structured != nil {
		data, err := json.Marshal(res.Structured)
		if err != nil {
			return tools.Result{}, err
		}
		if text := string(data); !strings.Contains(strings.Join(parts, "\n"), text) {
			parts = append(parts, "structured content: "+text)
		}
	}
	dir := m.opts.OutputDir
	if !spill {
		dir = ""
	}
	out, err := m.replyIn(parts, res.IsError, dir)
	out.Images = images
	out.Capture = !spill
	return out, err
}

// promptText is a prompt as it was asked for. Roles stay on it, because a prompt can
// be written as a conversation, but it's no one's message: it is a server's text.
func (m *Servers) promptText(res *sdk.GetPromptResult) []string {
	var out []string
	if res.Description != "" {
		out = append(out, res.Description)
	}
	for _, message := range res.Messages {
		if message == nil {
			continue
		}
		parts, _ := m.render([]sdk.Content{message.Content}, nil)
		for _, part := range parts {
			out = append(out, fmt.Sprintf("[%s]\n%s", message.Role, part))
		}
	}
	return out
}
