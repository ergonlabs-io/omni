package skillrec

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

func TestScansKeepLabelsAndWithholdValues(t *testing.T) {
	for in, want := range map[string]string{
		"Brokerage ••4821":                            "Brokerage ••4821",
		"Prices as of 2026-11-14":                     "Prices as of 2026-11-14",
		"  Total   value ":                            "Total value",
		"write to pat@example.com":                    Withheld,
		"call +1 (415) 555-0134":                      Withheld,
		"card 4111 2222 3333 4444":                    Withheld,
		"acct 12345678":                               Withheld,
		"IBAN GB82WEST12345698765432":                 Withheld,
		"ssn 123-45-6789":                             Withheld,
		"api_key=sk-abcdef0123456789abcdef0123456789": Withheld,
		"Authorization: Bearer abcdefghijklmnop":      Withheld,
	} {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
	for _, v := range []string{"$98,765.43", "12,345.67", "1 900,00 EUR", "42%"} {
		if !isValue(v) {
			t.Errorf("%q is a value", v)
		}
	}
	for _, v := range []string{"Holdings", "Brokerage ••4821", "Q3 report"} {
		if isValue(v) {
			t.Errorf("%q is a label", v)
		}
	}
}

func TestTemplatesDropIdentifiersAndQueries(t *testing.T) {
	for in, want := range map[string]string{
		"/accounts/BRK-4821-7731/holdings":                "/accounts/{account}/holdings",
		"/5512-0042/activity":                             "/{id}/activity",
		"/promo/holdings":                                 "/promo/holdings",
		"/v2/users/42abc?x=1":                             "/v2/users/{user}",
		"/companies/0f8fad5b-d9cb-469f-a165-70867728950e": "/companies/{company}",
		"/users/pat%40example.com/profile":                "/users/{user}/profile",
		"/members/pat@example.com":                        "/members/{member}",
	} {
		got, _, _ := template(in)
		if got != want {
			t.Errorf("template(%q) = %q, want %q", in, got, want)
		}
	}
}

// fakePane is the practice browser's record op, answering from a script of steps.
type fakePane struct {
	mu     sync.Mutex
	queue  []map[string]any
	drops  []map[string]any
	frames map[int]map[string]any
	output map[string]any
	calls  []string
}

func (f *fakePane) Do(_ context.Context, args map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	op, _ := args["do"].(string)
	f.calls = append(f.calls, op)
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
		out = map[string]any{"events": evs, "drops": f.drops, "frames": frames, "fresh": true}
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

func (f *fakePane) push(e map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, e)
}

func step(seq int, kind, path string, extra map[string]any) map[string]any {
	e := map[string]any{"seq": seq, "kind": kind, "t": int64(1000 + seq*100), "class": "navigate", "path_after": path, "requests": map[string]any{"non_get": 0, "aborted": 0}}
	for k, v := range extra {
		e[k] = v
	}
	return e
}

func link(name string) map[string]any {
	return map[string]any{"role": "link", "name": name, "matches": 1, "ancestors": []map[string]any{{"role": "main", "matches": 1, "matches_within": 1}}}
}

func begin(t *testing.T, s *Store, pane *fakePane) *Recorder {
	t.Helper()
	rec, err := Begin(context.Background(), Options{Store: s, Project: "prj_a", Skill: "read-portfolio", URL: "http://127.0.0.1:9/accounts", Pane: pane, Poll: time.Hour,
		Now: func() time.Time { return time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC) }, Zone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func drain(t *testing.T, rec *Recorder) {
	t.Helper()
	if _, err := rec.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A sign-in found later takes back what was taken on its page: the steps, their
// captures, and the frame of the step before.
func TestTakeBacksDeleteStepsAndCaptures(t *testing.T) {
	s := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	pane.push(step(1, KindNavigate, "/accounts", nil))
	pane.push(step(2, KindClick, "/login", map[string]any{"target": link("Sign in"), "under": true}))
	pane.frames[2] = frame(t, 20, 20, Rect{X: 2, Y: 2, W: 10, H: 10})
	pane.push(step(3, KindType, "/login", map[string]any{"class": "type", "target": map[string]any{"role": "textbox", "name": "User", "matches": 1}, "value": "pat-the-user"}))
	drain(t, rec)
	if fs, _ := s.Frames("prj_a", rec.ID()); len(fs) != 1 {
		t.Fatalf("frames %+v", fs)
	}
	pane.mu.Lock()
	pane.drops = []map[string]any{{"n": 1, "seqs": []int{3}, "frames_only": []int{2}}}
	pane.mu.Unlock()
	pane.push(step(4, KindSignin, "", map[string]any{"origin": "http://127.0.0.1:9"}))
	drain(t, rec)
	tr, err := rec.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range files(t, rec.r.dir) {
		if strings.Contains(data, "pat-the-user") {
			t.Fatalf("%s kept a taken-back value", path)
		}
	}
	if fs, _ := s.Frames("prj_a", rec.ID()); len(fs) != 0 {
		t.Fatalf("the frame of the step before a sign-in stays: %+v", fs)
	}
	if len(tr.Events) != 3 || tr.Events[1].FrameRef != "" || tr.Events[2].Kind != KindSignin {
		t.Fatalf("%s", dump(t, tr))
	}
}

func frame(t *testing.T, w, h int, allowed Rect) map[string]any {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"seq": 0, "png": base64.StdEncoding.EncodeToString(buf.Bytes()), "width": w, "height": h, "allowed": allowed, "remove": []Rect{}}
}

// Masking fills everything outside the allowed box, and each removed rect inside it,
// at the picture's own scale.
func TestMaskFillsOutsideTheTargetAtAnyScale(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 40)) // 20x20 CSS px at 2x
	for y := 0; y < 40; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{200, 200, 200, 255})
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	out, err := mask(buf.Bytes(), 20, 20, Rect{X: 5, Y: 5, W: 10, H: 10}, []Rect{{X: 8, Y: 8, W: 2, H: 2}})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := png.Decode(bytes.NewReader(out))
	black := func(x, y int) bool { r, g, b, _ := m.At(x, y).RGBA(); return r == 0 && g == 0 && b == 0 }
	for _, c := range []struct {
		x, y  int
		black bool
	}{{0, 0, true}, {9, 20, true}, {12, 12, false}, {28, 28, false}, {30, 12, true}, {18, 18, true}, {39, 39, true}} {
		if black(c.x, c.y) != c.black {
			t.Errorf("%d,%d black=%v", c.x, c.y, !c.black)
		}
	}
}

// Notes and output marks pass the scans; a pause is a gap; the output's value is a
// capture, and its context is page text.
func TestMarksNotesAndPauses(t *testing.T) {
	s := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	pane.push(step(1, KindNavigate, "/accounts/BRK-4821-7731/holdings", nil))
	drain(t, rec)
	if err := rec.Note("send it to pat@example.com"); err != nil {
		t.Fatal(err)
	}
	pane.output = map[string]any{"seq": 2, "of": 0, "t": 1300, "target": map[string]any{"role": "definition", "name": "", "matches": 1},
		"context": map[string]any{"label": "Total value", "region": "Summary", "period_text": "Prices as of 2026-11-14", "currency_text": "All values in USD"}, "value": "$12,345.67"}
	if _, err := rec.Output(context.Background(), "portfolio_total"); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Output(context.Background(), "Bad Name"); err == nil {
		t.Fatal("an output's name is checked")
	}
	if err := rec.Pause(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := rec.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if seq, err := rec.Mistake(); err != nil || seq != 1 {
		t.Fatalf("mistake %d %v", seq, err)
	}
	tr, err := rec.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Notes) != 1 || tr.Notes[0].Text != Withheld {
		t.Fatalf("notes %+v", tr.Notes)
	}
	if len(tr.Gaps) != 1 || tr.Gaps[0].AfterSeq != 1 || len(tr.Marks) != 1 || tr.Marks[0].By != "person" || !tr.Marks[0].Confirmed {
		t.Fatalf("gaps %+v marks %+v", tr.Gaps, tr.Marks)
	}
	out := eventsOf(tr, KindMarkOutput)
	if len(out) != 1 || out[0].Context.ValueRef == "" || out[0].Context.Label != "Total value" {
		t.Fatalf("%s", dump(t, tr))
	}
	for path, data := range traceFiles(t, rec.r.dir) {
		if strings.Contains(data, "12,345.67") || strings.Contains(data, "BRK-4821") {
			t.Fatalf("%s holds a literal", path)
		}
	}
	var v string
	if err := s.Capture("prj_a", tr.ID, out[0].Context.ValueRef, &v); err != nil || v != "$12,345.67" {
		t.Fatalf("%q %v", v, err)
	}
}

// accountTrace is a recording that visits two accounts, which may share a label.
func accountTrace(t *testing.T, s *Store, twin bool) *Recorder {
	t.Helper()
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	second := "Retirement ••5512"
	if twin {
		second = "Brokerage ••4821"
	}
	pane.push(step(1, KindNavigate, "/accounts", nil))
	pane.push(step(2, KindClick, "/accounts/BRK-4821-7731", map[string]any{"target": link("Brokerage ••4821")}))
	pane.push(step(3, KindNavigate, "/accounts", map[string]any{"how": "back"}))
	pane.push(step(4, KindClick, "/accounts/IRA-5512-0042", map[string]any{"target": link(second)}))
	drain(t, rec)
	if _, err := rec.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestBindingKeepsOnlyTheIdentifiersHMAC(t *testing.T) {
	s := NewStore(t.TempDir())
	rec := accountTrace(t, s, false)
	kc := keychaintest.New()
	tr, err := s.BindIdentity("prj_a", rec.ID(), kc, "prj_a")
	if err != nil {
		t.Fatal(err)
	}
	key, err := IdentityKey(kc, "prj_a", "read-portfolio", false)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Identity == nil || tr.Identity.ConfirmedBy != "person" || tr.Identity.IDRef != "" || tr.AttendedOnly ||
		tr.Identity.IDHMAC != skillrun.IdentityHMAC(key, tr.Origin, "prj_a", "BRK-4821-7731") {
		t.Fatalf("%+v", tr.Identity)
	}
	if _, ok := kc.Items()["prj_a/read-portfolio"]; !ok {
		t.Fatalf("the key is in the keychain, under the skill: %v", kc.Items())
	}
	// The binding survives a recompile, and nothing in the trace is the identifier.
	again, err := s.recompile("prj_a", rec.ID())
	if err != nil || again.Identity.IDHMAC != tr.Identity.IDHMAC {
		t.Fatalf("%v %+v", err, again.Identity)
	}
	for path, data := range traceFiles(t, rec.r.dir) {
		if strings.Contains(data, "BRK-4821-7731") || strings.Contains(data, hex.EncodeToString(key)) {
			t.Fatalf("%s holds the identifier or the key", path)
		}
	}
}

func TestBindingRefusesTwoAccountsWithOneLabel(t *testing.T) {
	s := NewStore(t.TempDir())
	rec := accountTrace(t, s, true)
	kc := keychaintest.New()
	if _, err := s.BindIdentity("prj_a", rec.ID(), kc, "prj_a"); !errors.Is(err, ErrSameLabel) {
		t.Fatalf("got %v", err)
	}
	if len(kc.Items()) != 0 {
		t.Fatal("a refused binding made a key")
	}
}

func TestALabelOnlySiteIsAttendedOnly(t *testing.T) {
	s := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	pane.push(step(1, KindNavigate, "/accounts", nil))
	pane.push(step(2, KindClick, "/account", map[string]any{"target": link("Brokerage ••4821")}))
	drain(t, rec)
	if _, err := rec.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	tr, err := s.BindIdentity("prj_a", rec.ID(), keychaintest.New(), "prj_a")
	if err != nil {
		t.Fatal(err)
	}
	if !tr.AttendedOnly || tr.Identity.Source.Kind != "label" || tr.Identity.IDHMAC != "" {
		t.Fatalf("%s", dump(t, tr))
	}
}

func TestIdentityKeysNeedAKeychainAndNeverReappearQuietly(t *testing.T) {
	if _, err := IdentityKey(keychain.None(), "prj_a", "x", true); !errors.Is(err, ErrNoKeychain) {
		t.Fatalf("no keychain: %v", err)
	}
	kc := keychaintest.New()
	if _, err := IdentityKey(kc, "prj_a", "x", false); !errors.Is(err, ErrRebind) {
		t.Fatalf("missing key: %v", err)
	}
	if len(kc.Items()) != 0 {
		t.Fatal("a run made a key")
	}
	s := NewStore(t.TempDir())
	rec := accountTrace(t, s, false)
	if _, err := s.BindIdentity("prj_a", rec.ID(), keychain.None(), "prj_a"); !errors.Is(err, ErrNoKeychain) {
		t.Fatalf("binding with no keychain: %v", err)
	}
}

// Retention: captures go at capture_retention_days, or at a restart when that is 0,
// and the key with them; a trace no version cites goes at 30 days.
func TestRetention(t *testing.T) {
	home := t.TempDir()
	s := NewStore(home)
	rec := accountTrace(t, s, false)
	caps := filepath.Join(rec.r.dir, "captures")
	if err := s.Sweep(7, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(caps, "key")); err != nil {
		t.Fatal("a sweep took captures younger than retention")
	}
	s.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	if err := s.Sweep(7, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(caps); !os.IsNotExist(err) {
		t.Fatal("captures outlived retention")
	}
	if tr, err := s.Trace("prj_a", rec.ID()); err != nil || len(tr.Events) != 4 {
		t.Fatalf("the trace stays: %v", err)
	}
	s.now = func() time.Time { return time.Now().Add(31 * 24 * time.Hour) }
	if err := s.Sweep(7, func(event.ProjectID, string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rec.r.dir); err != nil {
		t.Fatal("a cited trace went")
	}
	if err := s.Sweep(7, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rec.r.dir); !os.IsNotExist(err) {
		t.Fatal("a trace outlived 30 days")
	}
	// At 0 days, a restart takes every recording's captures.
	s.now = time.Now
	rec2 := accountTrace(t, s, false)
	if err := s.Recover(0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rec2.r.dir, "captures")); !os.IsNotExist(err) {
		t.Fatal("captures outlived a restart at 0 days")
	}
}

func TestPurgingAProjectTakesRecordingsAndKeys(t *testing.T) {
	s := NewStore(t.TempDir())
	rec := accountTrace(t, s, false)
	kc := keychaintest.New()
	if _, err := s.BindIdentity("prj_a", rec.ID(), kc, "prj_a"); err != nil {
		t.Fatal(err)
	}
	if err := s.PurgeProject("prj_a", kc); err != nil {
		t.Fatal(err)
	}
	if len(kc.Items()) != 0 {
		t.Fatalf("keys left: %v", kc.Items())
	}
	if metas, _ := s.List("prj_a"); len(metas) != 0 {
		t.Fatalf("recordings left: %v", metas)
	}
}

// A trace from another project isn't there.
func TestRecordingsBelongToTheirProject(t *testing.T) {
	s := NewStore(t.TempDir())
	rec := accountTrace(t, s, false)
	if _, err := s.Trace("prj_b", rec.ID()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another project read it: %v", err)
	}
	if _, err := s.Trace("prj_a", "../x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a path for an ID: %v", err)
	}
}
