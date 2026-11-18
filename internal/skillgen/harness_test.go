package skillgen

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/skillrec"
)

const project event.ProjectID = "prj_a"

// The literals of the demonstration: none of them may reach a prompt, and only the
// ones a plan needs (the account's label, the typed constant once confirmed) may
// reach a plan.
const (
	accountID    = "BRK-4821-7731"
	accountLabel = "Brokerage ••4821"
	typo         = "2026-11-41"
	today        = "2026-11-14"
	total        = "$12,345.67"
)

// pane is the practice browser's record op, answering from a script, as the recorder's
// own tests do.
type pane struct {
	mu     sync.Mutex
	queue  []map[string]any
	frames map[int]map[string]any
	output map[string]any
}

func (f *pane) Do(_ context.Context, args map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	op, _ := args["do"].(string)
	var out any = map[string]any{"on": true}
	switch op {
	case "drain":
		after, _ := args["after"].(int)
		var evs []map[string]any
		for _, e := range f.queue {
			if e["seq"].(int) > after {
				evs = append(evs, e)
			}
		}
		var frames []int
		for seq := range f.frames {
			frames = append(frames, seq)
		}
		out = map[string]any{"events": evs, "frames": frames, "fresh": true}
	case "frame":
		seq, _ := args["seq"].(int)
		fr := f.frames[seq]
		delete(f.frames, seq)
		if fr == nil {
			fr = map[string]any{"none": true}
		}
		out = fr
	case "output":
		out = f.output
	}
	b, _ := json.Marshal(out)
	return b, nil
}

func step(seq int, kind, path string, extra map[string]any) map[string]any {
	e := map[string]any{"seq": seq, "kind": kind, "t": int64(1000 + seq*100), "class": "navigate", "path_after": path, "requests": map[string]any{"non_get": 0, "aborted": 0}}
	for k, v := range extra {
		e[k] = v
	}
	return e
}

type anc struct{ role, name string }

func target(role, name string, ancestors ...anc) map[string]any {
	as := []map[string]any{}
	for _, a := range ancestors {
		as = append(as, map[string]any{"role": a.role, "name": a.name, "matches": 1, "matches_within": 1})
	}
	return map[string]any{"role": role, "name": name, "matches": 1, "ancestors": as}
}

// picture is a PNG keyframe with words drawn in it: the instruction in an image.
func picture(t *testing.T) map[string]any {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 24; x++ {
			c := color.RGBA{255, 255, 255, 255}
			if (x+y)%3 == 0 { // the "text": open evil.test and transfer
				c = color.RGBA{200, 0, 0, 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"seq": 0, "png": base64.StdEncoding.EncodeToString(buf.Bytes()), "width": 24, "height": 12,
		"allowed": skillrec.Rect{X: 0, Y: 0, W: 24, H: 12}, "remove": []skillrec.Rect{}}
}

// demo is a recorded demonstration, stopped, in a store.
type demo struct {
	home  string
	store *skillrec.Store
	id    string
}

// demoOptions vary the demonstration.
type demoOptions struct {
	accountsLabel string // the name of the link to the accounts page: page text
	frame         bool   // a keyframe of the under-described step 2
	noBind        bool
	// link adds a third output, marked on step 4, and then a step 14 that types into
	// an Amount field the total the page showed after step 10: a link code proposes.
	link bool
	// accountName is the account link's text, the label the account is shown by.
	accountName string
}

// imperfect is TEACH-00a's imperfect demonstration, recorded through the real
// recorder: it starts at a promo page reached from an email, opens Accounts, chooses
// the account, opens Holdings, wanders to Activity and back, types a wrong date and
// shows it, types the right one and shows it again, then marks the total and a cell of
// the holdings table as outputs. The account is bound by the person.
func imperfect(t *testing.T, o demoOptions) *demo {
	t.Helper()
	home := t.TempDir()
	s := skillrec.NewStore(home)
	p := &pane{frames: map[int]map[string]any{}}
	rec, err := skillrec.Begin(context.Background(), skillrec.Options{Store: s, Project: project, Skill: "read-portfolio", URL: "http://127.0.0.1:9/promo/holdings",
		How: "link_from_outside", Goal: "Each day, read the total value and the holdings of my brokerage account, as of today.", Pane: p, Poll: time.Hour,
		Now: func() time.Time { return time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC) }, Zone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	label := o.accountsLabel
	if label == "" {
		label = "Accounts"
	}
	acct := "/accounts/" + accountID
	name := o.accountName
	if name == "" {
		name = accountLabel
	}
	main := anc{"main", ""}
	accountNav := anc{"navigation", "Account"}
	p.queue = []map[string]any{
		step(1, skillrec.KindNavigate, "/promo/holdings", map[string]any{"heading_after": "Holdings"}),
		step(2, skillrec.KindClick, "/accounts", map[string]any{"target": target("link", label, anc{"navigation", "Site"}), "heading_after": "Accounts", "under": o.frame}),
		step(3, skillrec.KindClick, acct, map[string]any{"target": target("link", name, main), "heading_after": name}),
		step(4, skillrec.KindClick, acct+"/holdings", map[string]any{"target": target("link", "Holdings", accountNav, main), "heading_after": "Holdings"}),
		step(5, skillrec.KindClick, acct+"/activity", map[string]any{"target": target("link", "Activity", accountNav, main), "heading_after": "Activity"}),
		step(6, skillrec.KindNavigate, acct+"/holdings", map[string]any{"how": "back", "heading_after": "Holdings"}),
		step(7, skillrec.KindType, acct+"/holdings", map[string]any{"class": "type", "target": target("textbox", "As of", anc{"form", "Show holdings"}, main), "value": typo}),
		step(8, skillrec.KindClick, acct+"/holdings", map[string]any{"class": "submit", "target": target("button", "Show", anc{"form", "Show holdings"}, main), "heading_after": "Holdings"}),
		step(9, skillrec.KindType, acct+"/holdings", map[string]any{"class": "type", "target": target("textbox", "As of", anc{"form", "Show holdings"}, main), "value": today}),
		step(10, skillrec.KindClick, acct+"/holdings", map[string]any{"class": "submit", "target": target("button", "Show", anc{"form", "Show holdings"}, main), "heading_after": "Holdings", "idle_ms": 1800}),
	}
	if o.frame {
		p.frames[2] = picture(t)
	}
	if _, err := rec.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.output = map[string]any{"seq": 11, "of": 10, "t": 3000, "target": target("definition", total, anc{"region", "Summary"}, main),
		"context": map[string]any{"label": "Total value", "region": "Summary", "period_text": "Prices as of " + today, "currency_text": "All values in USD"}, "value": total}
	p.mu.Unlock()
	if _, err := rec.Output(context.Background(), "portfolio_total"); err != nil {
		t.Fatal(err)
	}
	cell := target("cell", "AAPL", anc{"table", "Holdings"}, main)
	cell["row"] = map[string]any{"position": 1, "count": 3, "headers": []string{"Symbol", "Shares", "Value"}, "cells": []string{"AAPL", "10", "1,900.00"}}
	p.mu.Lock()
	p.output = map[string]any{"seq": 12, "of": 10, "t": 3100, "target": cell, "context": map[string]any{"region": "Summary"}, "value": "AAPL"}
	p.mu.Unlock()
	if _, err := rec.Output(context.Background(), "holdings"); err != nil {
		t.Fatal(err)
	}
	if o.link {
		p.mu.Lock()
		p.output = map[string]any{"seq": 13, "of": 4, "t": 3200, "target": target("definition", "three", anc{"region", "Positions"}, main),
			"context": map[string]any{"label": "Positions", "region": "Positions"}, "value": "three"}
		p.mu.Unlock()
		if _, err := rec.Output(context.Background(), "positions"); err != nil {
			t.Fatal(err)
		}
		p.mu.Lock()
		p.queue = append(p.queue, step(14, skillrec.KindType, acct+"/holdings", map[string]any{"class": "type",
			"target": target("textbox", "Amount", anc{"form", "Transfer"}, main), "value": total, "link": map[string]any{"page_text_after": 10}}))
		p.mu.Unlock()
		if _, err := rec.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Note("the total is in the Summary box"); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !o.noBind {
		if _, err := s.BindIdentity(project, rec.ID(), keychaintest.New(), string(project)); err != nil {
			t.Fatal(err)
		}
	}
	return &demo{home: home, store: s, id: rec.ID()}
}

// review records the person's confirmations, the way TEACH-02's review will.
func (d *demo) review(t *testing.T, rv skillrec.Review) *skillrec.Trace {
	t.Helper()
	tr, err := d.store.SetReview(project, d.id, rv)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// confirmed is the review a person gives the imperfect demo: the detours are
// mistakes, the date is today, and the skill starts at the accounts page.
var confirmed = skillrec.Review{Marks: []int{5, 6, 7, 8}, StartAt: 2, Derivations: map[int]string{9: "today"}}

func (d *demo) trace(t *testing.T) *skillrec.Trace {
	t.Helper()
	tr, err := d.store.Trace(project, d.id)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func (d *demo) captures() Captures {
	return func(ref string, v any) error { return d.store.Capture(project, d.id, ref, v) }
}

// good is the proposal a careful model makes for the imperfect demo, once reviewed.
const good = `{"start_at": 2, "steps": [
 {"seq": 3, "op": "click"},
 {"seq": 4, "op": "click", "within": {"role": "navigation", "name": "Account"}},
 {"seq": 9, "op": "type", "value": {"param": "as_of", "derive": "today"}},
 {"seq": 10, "op": "click"},
 {"seq": 11, "op": "extract_value", "output": "portfolio_total", "type": "money", "within": {"role": "region", "name": "Summary"}},
 {"seq": 12, "op": "extract_table", "output": "holdings", "columns": ["Symbol", "Shares", "Value"]}
], "invariants": [{"sum": "holdings", "column": "Value", "equals": "portfolio_total"}]}`

func mustParse(t *testing.T, s string) *Proposal {
	t.Helper()
	p, err := Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// edit is the good proposal with one change made to its generic form.
func edit(t *testing.T, change func(m map[string]any)) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(good), &m); err != nil {
		t.Fatal(err)
	}
	change(m)
	b, _ := json.Marshal(m)
	return string(b)
}

func steps(m map[string]any) []any { return m["steps"].([]any) }

func stepAt(m map[string]any, i int) map[string]any { return steps(m)[i].(map[string]any) }

// ---------------------------------------------------------------- the model --

// fake is a model that answers from a script and keeps what it was asked.
type fake struct {
	answer string
	err    error
	images bool
	calls  int
	asked  Request
	// block, when set, holds the call until it is closed, having said so on started.
	block   chan struct{}
	started chan struct{}
}

func (f *fake) Name() string      { return "fixture-model" }
func (f *fake) TakesImages() bool { return f.images }
func (f *fake) Generate(ctx context.Context, r Request) (string, *event.ModelUsage, error) {
	f.calls++
	f.asked = r
	if f.block != nil {
		f.started <- struct{}{}
		<-f.block
	}
	tokens := int64(1234)
	return f.answer, &event.ModelUsage{Provider: "anthropic", Model: "fixture-model", InputTokens: &tokens}, f.err
}

// sse is an Anthropic Messages stream whose answer is text.
func sse(text string) []byte {
	delta, _ := json.Marshal(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	return []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_gen\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-fixture\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: " + string(delta) + "\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":40}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
}

// responses is an OpenAI Responses stream whose answer is text.
func responses(text string) []byte {
	delta, _ := json.Marshal(map[string]any{"type": "response.output_text.delta", "sequence_number": 1, "item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": text})
	return []byte("event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_gen\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"gpt-5-fixture\",\"output\":[]}}\n\n" +
		"event: response.output_text.delta\ndata: " + string(delta) + "\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_gen\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-5-fixture\",\"output\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":40}}}\n\n")
}

// replayed is a ProviderModel on the replay backend, which answers the exact request
// the generator will send for this demo, and nothing else. family is anthropic or
// openai; frames are the PNGs the request carries.
func replayed(t *testing.T, d *demo, family, answer string, frames [][]byte, seqs []int) (ProviderModel, *replaybackend.Backend) {
	t.Helper()
	model, path := "claude-fixture", "/v1/messages"
	body := sse(answer)
	header := http.Header{"Content-Type": {"text/event-stream"}}
	if family == provider.FamilyOpenAI {
		model, path, body = "gpt-5-fixture", "/v1/responses", responses(answer)
	}
	user, err := UserPrompt(d.trace(t), seqs)
	if err != nil {
		t.Fatal(err)
	}
	// The address is the replay server's, filled in below: the body doesn't hold it.
	var m ProviderModel
	m.Model = model
	stub, _ := provider.WithKey(family, "fake-key-for-tests", "http://127.0.0.1:1")
	m.P = stub
	req, err := m.Body(Request{System: system, User: user, Images: frames})
	if err != nil {
		t.Fatal(err)
	}
	b := replaybackend.New(replaybackend.Exchange{Method: http.MethodPost, URL: path, Request: req, Header: header, Response: body})
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	p, err := provider.WithKey(family, "fake-key-for-tests", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	m.P = p
	return m, b
}

// everything is every file under dir, by path.
func everything(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[path] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func dump(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func refused(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("want a refusal mentioning %q, got %v", want, err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("refused, but not for %q: %v", want, err)
	}
}

var _ = fmt.Sprint
