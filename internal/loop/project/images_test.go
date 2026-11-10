package project

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

var bothFamilies = []string{provider.FamilyAnthropic, provider.FamilyOpenAI}

func picturesOf(n int) []event.Image {
	var out []event.Image
	for i := range n {
		out = append(out, event.Image{MediaType: "image/png", SHA256: fmt.Sprintf("%064d", i), Size: 3})
	}
	return out
}

// seeing is a conversation on a model known to take images.
func seeing(t *testing.T, family string) *conversation {
	t.Helper()
	p := spec(family)
	p.Model = map[string]string{provider.FamilyAnthropic: "claude-opus-5-5", provider.FamilyOpenAI: "gpt-5.1"}[family]
	item, err := Freeze(p)
	if err != nil {
		t.Fatal(err)
	}
	c := &conversation{t: t, family: family}
	c.add(item)
	return c
}

func anyImage(event.Image) ([]byte, bool) { return []byte("png"), true }

// imageCall logs a response with one call that showed images.
func imageCall(c *conversation, id string, images []event.Image) {
	c.respond("out:"+id, "", id)
	c.body("tool:"+id, event.ToolCall{
		ToolCallID: event.ToolCallID(id), Tool: "read", ToolKind: event.ToolKindRead, Title: "Read",
		Status: event.ToolCompleted, RawOutput: json.RawMessage(`{"note":"an image"}`), Images: images,
	})
}

func TestImagesReachTheModelInBothDialects(t *testing.T) {
	wants := map[string][]string{
		provider.FamilyAnthropic: {
			`{"type":"tool_result","tool_use_id":"c1","content":[{"type":"text","text":"note: an image"},`,
			`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"cG5n"}}]`,
		},
		provider.FamilyOpenAI: {
			`{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"note: an image"},`,
			`{"type":"input_image","image_url":"data:image/png;base64,cG5n"}]}`,
		},
	}
	for _, family := range bothFamilies {
		t.Run(family, func(t *testing.T) {
			c := seeing(t, family)
			c.user("u1", "look")
			imageCall(c, "c1", picturesOf(1))
			req, err := Project(c.entries, Policy{Images: anyImage})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range wants[family] {
				if !strings.Contains(string(req.Body), want) {
					t.Errorf("no %s in\n%s", want, req.Body)
				}
			}
			if !json.Valid(req.Body) {
				t.Errorf("not JSON: %s", req.Body)
			}
		})
	}
}

// A session frozen before images keeps the bytes it would have had without them.
func TestAnOldVersionNeverSendsAnImage(t *testing.T) {
	for _, family := range bothFamilies {
		for version := 1; version <= 3; version++ {
			with, without := seeing(t, family), seeing(t, family)
			for _, c := range []*conversation{with, without} {
				c.user("u1", "look")
			}
			imageCall(with, "c1", picturesOf(1))
			imageCall(without, "c1", nil)
			a, err := Project(with.entries, Policy{Version: version, Images: anyImage})
			if err != nil {
				t.Fatal(err)
			}
			b, err := Project(without.entries, Policy{Version: version, Images: anyImage})
			if err != nil {
				t.Fatal(err)
			}
			if string(a.Body) != string(b.Body) {
				t.Errorf("%s version %d changed:\n got %s\nwant %s", family, version, a.Body, b.Body)
			}
		}
	}
}

func TestAnImageThatCantGoReadsAsText(t *testing.T) {
	for _, family := range bothFamilies {
		cases := map[string]struct {
			load  func(event.Image) ([]byte, bool)
			model string
		}{
			"nothing to load with": {},
			"file is gone":         {load: func(event.Image) ([]byte, bool) { return nil, false }},
			"model can't take it":  {load: anyImage, model: "test-model"},
		}
		for name, tc := range cases {
			t.Run(family+"/"+name, func(t *testing.T) {
				c := seeing(t, family)
				if tc.model != "" {
					c = newConversation(t, family)
				}
				c.user("u1", "look")
				imageCall(c, "c1", picturesOf(1))
				req, err := Project(c.entries, Policy{Images: tc.load})
				if err != nil {
					t.Fatal(err)
				}
				body := string(req.Body)
				if !strings.Contains(body, versions[Version].unseen) {
					t.Errorf("nothing says the image isn't there: %s", body)
				}
				if strings.Contains(body, "base64") {
					t.Errorf("an image went: %s", body)
				}
			})
		}
	}
}

func TestARequestHoldsTheNewestImages(t *testing.T) {
	c := seeing(t, provider.FamilyAnthropic)
	c.user("u1", "look")
	for i := range maxRequestImages + 3 {
		imageCall(c, fmt.Sprintf("c%d", i), picturesOf(1))
	}
	// Version 4 shows the newest 20; a later one drops images in batches.
	req, err := Project(c.entries, Policy{Version: 4, Images: anyImage})
	if err != nil {
		t.Fatal(err)
	}
	body := string(req.Body)
	if got := strings.Count(body, `"type":"image"`); got != maxRequestImages {
		t.Errorf("%d images, want %d", got, maxRequestImages)
	}
	if got := strings.Count(body, versions[Version].unseen); got != 3 {
		t.Errorf("%d left out, want 3", got)
	}
	if first := strings.Index(body, versions[Version].unseen); first > strings.Index(body, `"type":"image"`) {
		t.Error("the images left out aren't the oldest")
	}
}

func TestARequestHoldsSoManyBytesOfImages(t *testing.T) {
	c := seeing(t, provider.FamilyAnthropic)
	c.user("u1", "look")
	big := picturesOf(1)
	big[0].Size = maxRequestImageBytes/2 + 1
	for i := range 3 {
		imageCall(c, fmt.Sprintf("c%d", i), big)
	}
	whole := func(img event.Image) ([]byte, bool) { return make([]byte, img.Size), true }
	req, err := Project(c.entries, Policy{Images: whole})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(req.Body), `"type":"image"`); got != 1 {
		t.Errorf("%d images, want 1", got)
	}
}

func TestAFailedCallShowsNothing(t *testing.T) {
	c := seeing(t, provider.FamilyAnthropic)
	c.user("u1", "look")
	c.respond("o", "", "c1")
	c.body("tool:c1", event.ToolCall{ToolCallID: "c1", Tool: "read", Status: event.ToolFailed, RawOutput: json.RawMessage(`"no"`), Images: picturesOf(1)})
	req, err := Project(c.entries, Policy{Images: anyImage})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(req.Body), `"type":"image"`) {
		t.Errorf("a failed call's image went: %s", req.Body)
	}
}

func TestAFreeformCallSaysItsImageIsntThere(t *testing.T) {
	block, ok := openai{}.shown(call{id: "c", freeform: true}, "x", []picture{{"image/png", []byte("p")}})
	if ok || block != nil {
		t.Errorf("a freeform call took an image: %s", block)
	}
}

// The moving cache breakpoint lands on a block that has to stay valid.
func TestImageResultCanTakeACacheBreakpoint(t *testing.T) {
	c := seeing(t, provider.FamilyAnthropic)
	c.user("u1", "look")
	imageCall(c, "c1", picturesOf(1))
	req, err := Project(roundTrip(t, c.entries), Policy{Images: anyImage})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(req.Body), `}]`+`,`+anthropicMarker+`}`) {
		t.Errorf("no breakpoint on the result: %s", req.Body)
	}
}

func TestShowsImages(t *testing.T) {
	c := seeing(t, provider.FamilyAnthropic)
	if !ShowsImages(c.entries) {
		t.Error("a new session on a known model should show images")
	}
	prefix := c.entries[0]
	body := prefix.Item.Body.(event.ContextPrefix)
	body.ProjectionVersion = 3
	prefix.Item.Body = body
	if ShowsImages([]event.Entry{prefix}) {
		t.Error("a session frozen at version 3 can't")
	}
}

func attachedMessage(c *conversation, id string, img event.Image) {
	c.body(id, event.UserMessage{Source: event.SourceHuman, Content: []event.Part{
		{Type: event.PartText, Text: "what is this?"},
		{Type: event.PartText, Text: "An image was attached.", Artifact: &event.Artifact{ID: "art_1"}, Image: &img},
	}})
}

func TestAnAttachedImageReachesTheModelInBothDialects(t *testing.T) {
	wants := map[string]string{
		provider.FamilyAnthropic: `{"type":"text","text":"An image was attached."},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"cG5n"}`,
		provider.FamilyOpenAI:    `{"type":"input_text","text":"An image was attached."},{"type":"input_image","image_url":"data:image/png;base64,cG5n"}]}`,
	}
	for _, family := range bothFamilies {
		t.Run(family, func(t *testing.T) {
			c := seeing(t, family)
			attachedMessage(c, "u1", picturesOf(1)[0])
			req, err := Project(roundTrip(t, c.entries), Policy{Images: anyImage})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(req.Body), wants[family]) {
				t.Errorf("no image in %s", req.Body)
			}
			if !json.Valid(req.Body) {
				t.Errorf("not JSON: %s", req.Body)
			}
		})
	}
}

func TestAnAttachedImageThatCantGoSaysSo(t *testing.T) {
	for _, family := range bothFamilies {
		c := seeing(t, family)
		attachedMessage(c, "u1", picturesOf(1)[0])
		req, err := Project(c.entries, Policy{}) // nothing to load with
		if err != nil {
			t.Fatal(err)
		}
		if body := string(req.Body); !strings.Contains(body, versions[Version].unattached) || strings.Contains(body, "base64") {
			t.Errorf("%s", body)
		}
	}
}

func TestAnOldVersionSendsAnAttachedImageAsItsNote(t *testing.T) {
	c := seeing(t, provider.FamilyAnthropic)
	attachedMessage(c, "u1", picturesOf(1)[0])
	req, err := Project(c.entries, Policy{Version: 3, Images: anyImage})
	if err != nil {
		t.Fatal(err)
	}
	if body := string(req.Body); strings.Contains(body, `"type":"image"`) || strings.Contains(body, "isn't shown") {
		t.Errorf("version 3 changed: %s", body)
	}
}

func TestMessagesAndCallsShareTheBudget(t *testing.T) {
	c := seeing(t, provider.FamilyAnthropic)
	attachedMessage(c, "u1", picturesOf(1)[0])
	for i := range maxRequestImages {
		imageCall(c, fmt.Sprintf("c%d", i), picturesOf(1))
	}
	req, err := Project(c.entries, Policy{Version: 4, Images: anyImage})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(req.Body), `"type":"image"`); got != maxRequestImages {
		t.Errorf("%d images", got)
	}
	if !strings.Contains(string(req.Body), versions[Version].unattached) {
		t.Error("the oldest image, the message's, should be the one left out")
	}
}

// A failed call shows nothing, so it can't use up what a request can hold.
func TestAFailedCallTakesNoRoom(t *testing.T) {
	c := seeing(t, provider.FamilyAnthropic)
	c.user("u1", "look")
	imageCall(c, "c0", picturesOf(1))
	c.respond("o", "", "bad")
	c.body("tool:bad", event.ToolCall{ToolCallID: "bad", Tool: "read", Status: event.ToolFailed, RawOutput: json.RawMessage(`"no"`), Images: picturesOf(maxRequestImages)})
	req, err := Project(c.entries, Policy{Images: anyImage})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(req.Body), `"type":"image"`); got != 1 {
		t.Errorf("%d images", got)
	}
}

// C1: one screenshot a step. Showing the newest 20, chosen again each time, drops
// the oldest image with every new one, so each request past the 20th differs from
// the one before early on. Dropping ten at a time breaks once in ten.
func TestTheImageWindowMovesInBatches(t *testing.T) {
	breaks := map[int]int{}
	for _, version := range []int{4, 5} {
		c := seeing(t, provider.FamilyOpenAI) // its only marker is in the prefix
		c.user("u1", "look")
		var last []byte
		for step := 1; step <= 40; step++ {
			imageCall(c, fmt.Sprintf("c%d", step), picturesOf(1))
			req, err := Project(c.entries, Policy{Version: version, Images: anyImage})
			if err != nil {
				t.Fatal(err)
			}
			shown := strings.Count(string(req.Body), `"type":"input_image"`)
			if version == 5 && (shown > maxRequestImages || (step > maxRequestImages && shown <= imageBatch)) {
				t.Errorf("step %d shows %d images", step, shown)
			}
			if last != nil && !strings.HasPrefix(string(req.Body), string(last[:len(last)-2])) {
				breaks[version]++
			}
			last = req.Body
		}
	}
	if breaks[4] != 20 || breaks[5] != 2 {
		t.Errorf("requests that differ early: %v, want 20 at version 4 and 2 at version 5", breaks)
	}
}

// C2: the summary request is the conversation as sent, so it shows the same images
// and captures, and reads the cache.
func TestTheSummaryRequestShowsWhatTheLastOneShowed(t *testing.T) {
	c := seeing(t, provider.FamilyOpenAI)
	c.user("u1", "look")
	imageCall(c, "c1", picturesOf(1))
	c.respond("r2", "", "c2")
	c.body("tool:c2", event.ToolCall{ToolCallID: "c2", Tool: "browser", Status: event.ToolCompleted,
		RawOutput: json.RawMessage(`"the capture's words"`), Capture: &event.Capture{SHA256: fmt.Sprintf("%064d", 9), Size: 4}})
	capture := func(event.Capture) ([]byte, bool) { return []byte(`"page text"`), true }
	p := Policy{Images: anyImage, Captures: capture}
	main, err := Project(c.entries, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		p     Policy
		share bool
	}{{Policy{}, false}, {p, true}} {
		req, err := Summarise(c.entries, c.last(), false, tc.p)
		if err != nil {
			t.Fatal(err)
		}
		share := strings.HasPrefix(string(req.Body), string(main.Body[:len(main.Body)-2]))
		if share != tc.share {
			t.Errorf("with loaders %v: summary starts with the last request: %v\n%s\n%s", tc.p.Images != nil, share, req.Body, main.Body)
		}
	}
}

// A session keeps its version when it is summarised, or the summary request would
// send every result in another form and match nothing.
func TestASummaryRendersAtTheSessionsVersion(t *testing.T) {
	c := newConversation(t, provider.FamilyAnthropic)
	frozen := c.entries[0].Item.Body.(event.ContextPrefix)
	frozen.ProjectionVersion = 4
	c.entries[0].Item.Body = frozen
	c.user("u", "go")
	c.respond("r", "", "c1")
	c.tool("c1", event.ToolCompleted, `{"n":1}`)
	req, err := Summarise(c.entries, c.last(), false, Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if req.Version != 4 || !strings.Contains(string(req.Body), `{\"n\":1}`) {
		t.Errorf("version %d: %s", req.Version, req.Body)
	}
}
