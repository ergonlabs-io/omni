package skillrec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A mock sign-in's email, password and code appear in no trace, capture or error: the
// identifier-first email page and the unlabelled split code boxes included. The trace
// says a sign-in happened, and nothing else of it.
func TestRecordKeepsTheSigninOut(t *testing.T) {
	r := newRig(t)
	s := &signin{}
	origin := r.site(s)
	p := r.record(StartRequest{Skill: "statements", URL: origin + "/signin"})
	dir := p.rec.r.dir
	p.typeInto("textbox", "Email", plantedEmail)
	p.click("button", "Continue")
	p.typeInto("textbox", "Password", plantedPassword)
	p.click("button", "Sign in")
	x, y := p.where("heading", "Check your phone")
	_, _ = x, y
	// The first box, then a digit a box: the page moves the focus on.
	bx, by := p.firstBox()
	p.clickAt(bx, by)
	for _, d := range plantedOTP {
		p.keys(string(d))
		// sleep: unconverted (C0-42 phase 2): the page moves focus a box per digit with no event to wait on
		time.Sleep(60 * time.Millisecond)
	}
	p.input(map[string]any{"type": "keydown", "key": "Tab"}, map[string]any{"type": "keyup", "key": "Tab"})
	p.settle()
	p.click("button", "Verify")
	p.click("link", "Statements")
	tr := p.stop()
	if err := p.rec.Err(); err != nil {
		t.Fatal(err)
	}
	for path, data := range files(t, dir) {
		for _, v := range []string{plantedEmail, plantedPassword, plantedOTP, "pat.planted"} {
			if strings.Contains(data, v) {
				t.Fatalf("%s holds a planted sign-in value %q", path, v)
			}
		}
	}
	var signins, typed int
	for _, e := range tr.Events {
		switch e.Kind {
		case KindSignin:
			signins++
			if e.Origin != origin {
				t.Fatalf("sign-in origin %q", e.Origin)
			}
		case KindType:
			typed++
		}
	}
	if signins != 1 || typed != 0 {
		t.Fatalf("signins %d, typed steps %d: %s", signins, typed, dump(t, tr))
	}
	last := tr.Events[len(tr.Events)-1]
	if last.Kind != KindClick || last.Target == nil || last.Target.Name != "Statements" {
		t.Fatalf("the step after the sign-in is kept: %s", dump(t, tr))
	}
	// No capture of a literal survived from the sign-in's pages.
	lits, _ := filepath.Glob(filepath.Join(dir, "captures", "lit-*.json"))
	if len(lits) != 0 {
		t.Fatalf("literals kept from a sign-in: %v", lits)
	}
}

// firstBox is the first of the split code boxes, which no locator names.
func (p *person) firstBox() (int, int) {
	p.t.Helper()
	var at struct {
		X, Y int
	}
	raw := p.do(map[string]any{"op": "record", "do": "locate", "locator": map[string]any{"role": "heading", "name": "Check your phone"}})
	_ = raw
	// The boxes sit under the heading, from the page's left margin.
	hx, hy := p.where("heading", "Check your phone")
	_ = hx
	at.X, at.Y = 16+14, hy+34
	return at.X, at.Y
}

// An account number in a row no step touches is in no keyframe that is sent: not as
// text, a picture, SVG text, canvas, CSS content or a frame from another origin.
// Nothing is sent before the person confirms the masked set, and the bytes sent are,
// by hash, the bytes they saw.
func TestRecordKeyframesAreMaskedAndHeld(t *testing.T) {
	r := newRig(t)
	other := r.site(&payees{})
	site := &payees{frame: other}
	origin := r.site(site)
	p := r.record(StartRequest{Skill: "payees", URL: origin + "/payees", Sites: []string{other}})
	p.click("button", "")
	tr := p.stop()
	var framed []Event
	for _, e := range tr.Events {
		if e.FrameRef != "" {
			framed = append(framed, e)
		}
	}
	if len(framed) != 1 || !framed[0].UnderDescribed || framed[0].Target == nil || framed[0].Target.Name != "" {
		t.Fatalf("one keyframe, of the under-described step: %s", dump(t, tr))
	}
	sent := 0
	err := r.svc.Store.SendFrames("prj_test", tr.ID, func(int, []byte) error { sent++; return nil })
	if !errors.Is(err, ErrNotConfirmed) || sent != 0 {
		t.Fatalf("sent before confirming: %v, %d", err, sent)
	}
	shown, err := r.svc.Store.Frames("prj_test", tr.ID)
	if err != nil || len(shown) != 1 {
		t.Fatalf("%v %+v", err, shown)
	}
	info, err := os.Stat(shown[0].Path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("a keyframe the person opens is 0600: %v %v", err, info)
	}
	if err := r.svc.Store.ConfirmFrames("prj_test", tr.ID, []string{shown[0].SHA256}); err != nil {
		t.Fatal(err)
	}
	var got [][]byte
	if err := r.svc.Store.SendFrames("prj_test", tr.ID, func(_ int, b []byte) error { got = append(got, b); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("sent %d", len(got))
	}
	sum := sha256.Sum256(got[0])
	if hex.EncodeToString(sum[:]) != shown[0].SHA256 {
		t.Fatal("the bytes sent aren't the bytes previewed")
	}
	img, err := png.Decode(bytes.NewReader(got[0]))
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	var shownPixels int
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			r, g, bl = r>>8, g>>8, bl>>8
			if r > 150 && g < 90 && bl < 90 {
				t.Fatalf("a red pixel at %d,%d of %v: the planted row, or the target's picture, shows", x, y, b)
			}
			if r > 100 || g > 100 || bl > 100 {
				shownPixels++
			}
		}
	}
	if shownPixels == 0 {
		t.Fatal("the frame is all fill: nothing of the target shows")
	}
	// A frame changed after the confirmation stops the send.
	if err := os.WriteFile(shown[0].Path, append(got[0], 0), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.SendFrames("prj_test", tr.ID, func(int, []byte) error { t.Fatal("sent a changed frame"); return nil }); !errors.Is(err, ErrNotConfirmed) {
		t.Fatalf("changed frame: %v", err)
	}
	for path, data := range traceFiles(t, p.rec.r.dir) {
		if strings.Contains(data, plantedAccount) {
			t.Fatalf("%s holds the planted account number", path)
		}
	}
}

// A daemon that stops mid-recording leaves it interrupted, up to its last whole step:
// a half-written line is no step.
func TestRecordInterruptedByARestart(t *testing.T) {
	r := newRig(t)
	origin := r.site(&broker{})
	p := r.record(StartRequest{Skill: "read-portfolio", URL: origin + "/accounts"})
	p.click("link", accountLabel)
	p.click("link", "Holdings")
	p.rec.Abandon()
	j, err := os.OpenFile(filepath.Join(p.rec.r.dir, "journal.jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.WriteString(`{"op":"event","event":{"seq":99,"kind":"cli`); err != nil {
		t.Fatal(err)
	}
	j.Close()
	if err := r.svc.Store.Recover(7); err != nil {
		t.Fatal(err)
	}
	tr, err := r.svc.Store.Trace("prj_test", p.rec.ID())
	if err != nil {
		t.Fatal(err)
	}
	if tr.State != StateInterrupted || len(tr.Events) != 3 || tr.Events[2].Target == nil || tr.Events[2].Target.Name != "Holdings" {
		t.Fatalf("interrupted: %s", dump(t, tr))
	}
}

// A password field that appears on a page after the person typed there takes back what
// they typed on it: the steps, and their captures.
func TestRecordDropsAPageWhoseCredentialFieldAppearsLater(t *testing.T) {
	r := newRig(t)
	origin := r.site(&signin{})
	p := r.record(StartRequest{Skill: "workspace", URL: origin + "/stepup"})
	p.typeInto("textbox", "Workspace", "acme-planted-ws")
	p.typeInto("textbox", "Username", plantedUser)
	p.click("button", "Next")
	p.where("textbox", "Password")
	p.settle()
	tr := p.stop()
	for path, data := range files(t, p.rec.r.dir) {
		for _, v := range []string{plantedUser, "acme-planted-ws"} {
			if strings.Contains(data, v) {
				t.Fatalf("%s holds %q after the page turned out to be a sign-in", path, v)
			}
		}
	}
	for _, e := range tr.Events {
		if e.Kind == KindType || e.Kind == KindClick {
			t.Fatalf("a step on the sign-in page stayed: %s", dump(t, tr))
		}
	}
	if len(eventsOf(tr, KindSignin)) != 1 {
		t.Fatalf("no sign-in: %s", dump(t, tr))
	}
}
