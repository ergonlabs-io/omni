package mcp

import (
	"bytes"
	"image"
	"image/png"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/tools"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAnImageGoesToTheModelAsWhatItIs(t *testing.T) {
	t.Parallel()
	m := &Servers{}
	store := &tools.ImageStore{Root: t.TempDir(), Session: "s"}
	// The server's word for the type counts for nothing.
	res, err := m.output(toolResult{Content: []sdk.Content{&sdk.ImageContent{Data: tinyPNG(t), MIMEType: "text/html"}}}, store)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 1 || res.Images[0].MediaType != "image/png" {
		t.Fatalf("%+v", res.Images)
	}
	if !strings.Contains(string(res.Output), "shown below") {
		t.Errorf("%s", res.Output)
	}
}

func TestAnImageThatCantBeShownIsSaidToBeSo(t *testing.T) {
	t.Parallel()
	m := &Servers{}
	store := &tools.ImageStore{Root: t.TempDir(), Session: "s"}
	cases := map[string]*tools.ImageStore{"no store": nil, "not an image": store}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			res, err := m.output(toolResult{Content: []sdk.Content{&sdk.ImageContent{Data: []byte("junk"), MIMEType: "image/png"}}}, s)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Images) != 0 || strings.Contains(string(res.Output), "shown below") {
				t.Errorf("%s %+v", res.Output, res.Images)
			}
		})
	}
}

func TestACallShowsSoManyImages(t *testing.T) {
	t.Parallel()
	m := &Servers{}
	var blocks []sdk.Content
	for range maxCallImages + 2 {
		blocks = append(blocks, &sdk.ImageContent{Data: tinyPNG(t), MIMEType: "image/png"})
	}
	res, err := m.output(toolResult{Content: blocks}, &tools.ImageStore{Root: t.TempDir(), Session: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != maxCallImages {
		t.Errorf("%d images", len(res.Images))
	}
}
