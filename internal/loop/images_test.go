package loop

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

func onePixel(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A file is a file, whatever is in it: reading one takes in nothing from outside that
// reading its text wouldn't, and neither marks the session.
func TestReadingAnImageLeavesTheSessionClean(t *testing.T) {
	t.Parallel()
	b := newBench(t, serve(anthropicStream(call("c1", "read", `{"path":"a.png"}`))), serve(anthropicStream(text("A black dot."))))
	b.family, b.model, b.imageRoot = provider.FamilyAnthropic, "claude-test", t.TempDir()
	b.file("a.png", onePixel(t))
	b.say("what is this?")
	b.complete(1)
	if done := finalCall(t, b.entries(), "c1"); len(done.Images) != 1 {
		t.Fatalf("%+v", done)
	}
	for _, e := range b.entries() {
		if e.Item.Kind() == event.KindTaint {
			t.Fatalf("%+v", e)
		}
	}
}

// The whole way: a read of a picture, its place on the log, and the next request.
func TestAReadImageReachesTheNextRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		family, model string
		stream        func(...part) []byte
		want          string
	}{
		{provider.FamilyAnthropic, "claude-test", anthropicStream, `"media_type":"image/png","data":"`},
		{provider.FamilyOpenAI, "gpt-5-test", openaiStream, `"image_url":"data:image/png;base64,`},
	}
	for _, c := range cases {
		t.Run(c.family, func(t *testing.T) {
			b := newBench(t, serve(c.stream(call("c1", "read", `{"path":"a.png"}`))), serve(c.stream(text("A black dot."))))
			b.family, b.model, b.imageRoot = c.family, c.model, t.TempDir()
			picture := onePixel(t)
			b.file("a.png", picture)
			b.say("what is this?")
			b.complete(1)

			done := finalCall(t, b.entries(), "c1")
			if done.Status != event.ToolCompleted || len(done.Images) != 1 {
				t.Fatalf("%s: %s %+v", done.Status, done.RawOutput, done.Images)
			}
			if bytes.Contains(done.RawOutput, []byte(base64.StdEncoding.EncodeToString([]byte(picture)))) {
				t.Fatal("the picture is on the log")
			}
			next := string(b.backend.Requests()[1])
			if !strings.Contains(next, c.want+base64.StdEncoding.EncodeToString([]byte(picture))) {
				t.Fatalf("no image in %s", next)
			}
		})
	}
}

func TestAModelNotKnownToTakeImagesIsToldWhatTheFileSays(t *testing.T) {
	t.Parallel()
	b := newBench(t, serve(anthropicStream(call("c1", "read", `{"path":"a.png"}`))), serve(anthropicStream(text("It can't be read."))))
	b.family, b.model, b.imageRoot = provider.FamilyAnthropic, "some-local-model", t.TempDir()
	b.file("a.png", onePixel(t))
	b.say("what is this?")
	b.complete(1)
	done := finalCall(t, b.entries(), "c1")
	if done.Status != event.ToolCompleted || !bytes.Contains(done.RawOutput, []byte("can't look at pictures")) ||
		!bytes.Contains(done.RawOutput, []byte("pixels: 1 x 1")) || len(done.Images) != 0 {
		t.Fatalf("%s: %s", done.Status, done.RawOutput)
	}
}
