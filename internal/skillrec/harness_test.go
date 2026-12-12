package skillrec

// These record on the practice browser for real: omni's browser server from this build,
// on the installed Chrome, against practice sites on loopback, with a test acting as the
// person through the pane's own input path. They need what make browser-driver leaves
// in dist/ for this platform, and skip without (or fail, where OMNI_REQUIRE_BUNDLES=1
// says they were built).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if bundleRoot != "" {
		os.RemoveAll(bundleRoot)
	}
	os.Exit(code)
}

var bundleRoot string

// bundle is the driver as built, with this build's server in it, so the tests run what
// is in the repository and not what was last pinned.
var bundle = sync.OnceValues(func() (driver.Bundle, error) {
	src, err := filepath.Abs(filepath.Join("..", "..", "dist", "browser-driver", driver.Platform()))
	if err != nil {
		return driver.Bundle{}, err
	}
	runtime := filepath.Join(filepath.Dir(src), "node-runtime", driver.Platform())
	if _, err := os.Stat(filepath.Join(runtime, driver.NodePath)); err != nil {
		return driver.Bundle{}, fmt.Errorf("no driver in %s: run make browser-driver", filepath.Dir(src))
	}
	root, err := os.MkdirTemp("/tmp", "omnir")
	if err != nil {
		return driver.Bundle{}, err
	}
	bundleRoot = root
	build := filepath.Join(root, "build")
	if err := os.CopyFS(build, os.DirFS(src)); err != nil {
		return driver.Bundle{}, err
	}
	if err := os.Remove(filepath.Join(build, driver.ManifestName)); err != nil {
		return driver.Bundle{}, err
	}
	for _, name := range []string{driver.NodePath, "LICENSE.node"} {
		data, err := os.ReadFile(filepath.Join(runtime, filepath.FromSlash(name)))
		if err != nil {
			return driver.Bundle{}, err
		}
		to := filepath.Join(build, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return driver.Bundle{}, err
		}
		mode := os.FileMode(0o644)
		if name == driver.NodePath {
			mode = 0o755
		}
		if err := os.WriteFile(to, data, mode); err != nil {
			return driver.Bundle{}, err
		}
	}
	server, err := fs.Sub(driver.Servers, "server")
	if err != nil {
		return driver.Bundle{}, err
	}
	if err := os.RemoveAll(filepath.Join(build, "server")); err != nil {
		return driver.Bundle{}, err
	}
	if err := os.CopyFS(filepath.Join(build, "server"), server); err != nil {
		return driver.Bundle{}, err
	}
	manifest, err := driver.WriteManifest(build, driver.Platform())
	if err != nil {
		return driver.Bundle{}, err
	}
	b := driver.Bundle{Root: filepath.Join(root, "servers"), Platform: driver.Platform(), Manifest: manifest}
	if err := os.MkdirAll(filepath.Dir(b.Dir()), 0o700); err != nil {
		return driver.Bundle{}, err
	}
	return b, os.Rename(build, b.Dir())
})

// livePrerequisiteMissing skips, or fails where a gate requires the live tests.
func livePrerequisiteMissing(t *testing.T, reason any) {
	t.Helper()
	if os.Getenv("OMNI_REQUIRE_BUNDLES") == "1" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

func needBrowser(t *testing.T) (driver.Bundle, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("drives a real browser")
	}
	b, err := bundle()
	if err != nil {
		livePrerequisiteMissing(t, err)
	}
	chrome, err := driver.FindChrome()
	if err != nil {
		livePrerequisiteMissing(t, err)
	}
	if err := driver.AppsReachable(); err != nil {
		livePrerequisiteMissing(t, err)
	}
	return b, chrome.Path
}

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// rig is the daemon's recorder, as a test runs it, headless.
type rig struct {
	t        *testing.T
	fixtures *skillrun.Fixtures
	svc      *Service
	home     string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	b, chrome := needBrowser(t)
	r := &rig{t: t, fixtures: &skillrun.Fixtures{}, home: t.TempDir()}
	host := skillrun.NewHost(skillrun.HostOptions{Enabled: func() bool { return true }, Dir: shortDir(t), Root: b.Root, Driver: b, Chrome: chrome, Fixtures: r.fixtures})
	// OMNI_TEST_HEADED=1 records in a real window, as omni skill record does.
	r.svc = &Service{Store: NewStore(r.home), Host: host, Headed: os.Getenv("OMNI_TEST_HEADED") == "1", Now: func() time.Time { return time.Date(2026, 11, 14, 15, 0, 0, 0, time.UTC) }, Zone: time.UTC}
	t.Cleanup(r.svc.Close)
	return r
}

// site starts a practice site, as omni does.
func (r *rig) site(h http.Handler) string {
	r.t.Helper()
	x, err := r.fixtures.Start(h)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { x.Close() })
	return x.Origin()
}

// person is a test acting as the person in the recording's window, through the pane's
// input path, as a person's own clicks and keys go.
type person struct {
	t   *testing.T
	rec *Recorder
	l   *live
}

func (r *rig) record(q StartRequest) *person {
	r.t.Helper()
	if q.Project == "" {
		q.Project = "prj_test"
	}
	rec, err := r.svc.Start(context.Background(), q)
	if err != nil {
		r.t.Fatal(err)
	}
	r.svc.mu.Lock()
	l := r.svc.live[rec.ID()]
	r.svc.mu.Unlock()
	p := &person{t: r.t, rec: rec, l: l}
	p.settle()
	return p
}

func (p *person) do(args map[string]any) json.RawMessage {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := p.l.view.Do(ctx, args)
	if err != nil {
		p.t.Fatalf("%v: %v", args, err)
	}
	return out
}

// settle waits for the recorder to have taken in every step, with the page read again
// since it last changed, and for the moment after a step in which a navigation is
// still that step's to pass.
func (p *person) settle() {
	p.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var st struct {
			Pending int  `json:"pending"`
			Fresh   bool `json:"fresh"`
		}
		_ = json.Unmarshal(p.do(map[string]any{"op": "record", "do": "status"}), &st)
		if st.Pending == 0 && st.Fresh {
			// sleep: the moment after a step, in which a navigation is still that step's to pass, is what settle waits out
			time.Sleep(450 * time.Millisecond)
			if _, err := p.rec.Drain(context.Background()); err != nil {
				p.t.Fatal(err)
			}
			return
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(50 * time.Millisecond)
	}
	p.t.Fatal("the recorder didn't settle")
}

// where is the middle of the one element a locator names, on the viewport now.
func (p *person) where(role, name string) (int, int) {
	p.t.Helper()
	l := map[string]any{"role": role}
	if name != "" {
		l["name"] = name
	}
	var at struct {
		Matches int `json:"matches"`
		X, Y    *int
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		_ = json.Unmarshal(p.do(map[string]any{"op": "record", "do": "locate", "locator": l}), &at)
		if at.Matches == 1 && at.X != nil {
			return *at.X, *at.Y
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("%s %q: %d matches", role, name, at.Matches)
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(100 * time.Millisecond)
	}
}

func (p *person) input(events ...map[string]any) {
	p.t.Helper()
	p.do(map[string]any{"op": "input", "events": events})
}

func (p *person) clickAt(x, y int) {
	p.t.Helper()
	p.input(map[string]any{"type": "move", "x": x, "y": y}, map[string]any{"type": "down", "x": x, "y": y, "button": "left", "clicks": 1}, map[string]any{"type": "up", "x": x, "y": y, "button": "left", "clicks": 1})
}

func (p *person) click(role, name string) {
	p.t.Helper()
	x, y := p.where(role, name)
	p.clickAt(x, y)
	p.settle()
}

// typeInto clicks into a field, types, and leaves it with Tab, as a person does.
func (p *person) typeInto(role, name, text string) {
	p.t.Helper()
	x, y := p.where(role, name)
	p.clickAt(x, y)
	p.input(map[string]any{"type": "text", "text": text})
	p.input(map[string]any{"type": "keydown", "key": "Tab"}, map[string]any{"type": "keyup", "key": "Tab"})
	p.settle()
}

// typeKeys types into whatever has focus, then Tab.
func (p *person) keys(text string) {
	p.t.Helper()
	p.input(map[string]any{"type": "text", "text": text})
}

// status is the recorder's own count of what it holds.
func (p *person) status() (seq, pending int) {
	p.t.Helper()
	var st struct {
		Seq     int `json:"seq"`
		Pending int `json:"pending"`
	}
	_ = json.Unmarshal(p.do(map[string]any{"op": "record", "do": "status"}), &st)
	return st.Seq, st.Pending
}

// backs is how many back navigations the recording's journal holds.
func (p *person) backs() int {
	p.t.Helper()
	if _, err := p.rec.Drain(context.Background()); err != nil {
		p.t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(p.rec.r.dir, "journal.jsonl"))
	if err != nil {
		p.t.Fatal(err)
	}
	return strings.Count(string(data), `"how":"back"`)
}

// back goes back in history and waits for the recording to hold it as a back step: on
// a busy machine the recorder reads the history later than the person's next step is
// ready, so the wait is on that step, and not on a pause or on any step at all.
func (p *person) back() {
	p.t.Helper()
	was := p.backs()
	p.do(map[string]any{"op": "back"})
	deadline := time.Now().Add(15 * time.Second)
	for p.backs() == was {
		if time.Now().After(deadline) {
			p.t.Fatal("the recorder never took in the back")
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(50 * time.Millisecond)
	}
	p.settle()
}

// scroll scrolls the page and waits until the recorder has heard it, so the next step
// carries it.
func (p *person) scroll(dy int) {
	p.t.Helper()
	was := p.recStatus().Scrolled
	p.input(map[string]any{"type": "wheel", "x": 400, "y": 400, "dx": 0, "dy": dy})
	p.waitStatus("the recorder never heard the scroll", func(st recStatus) bool { return st.Scrolled > was })
	p.settle()
}

// recStatus is the recorder's status, as the practice browser gives it.
type recStatus struct {
	Seq     int `json:"seq"`
	Pending int `json:"pending"`
	// Scrolled is how many scrolls the recorder has heard, and Histories how many
	// history reads have come back, kept or not.
	Scrolled  int `json:"scrolled"`
	Histories int `json:"histories"`
}

func (p *person) recStatus() recStatus {
	p.t.Helper()
	var st recStatus
	if err := json.Unmarshal(p.do(map[string]any{"op": "record", "do": "status"}), &st); err != nil {
		p.t.Fatal(err)
	}
	return st
}

// waitStatus waits until the recorder's status is as ok wants, or fails with why.
func (p *person) waitStatus(why string, ok func(recStatus) bool) {
	p.t.Helper()
	// sleep: poll interval of a deadline-bounded poll; the status is read on request only
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok(p.recStatus()) {
			return
		}
	}
	p.t.Fatal(why)
}

func (p *person) stop() *Trace {
	p.t.Helper()
	tr, err := p.rec.Stop(context.Background())
	if err != nil {
		p.t.Fatal(err)
	}
	return tr
}

// files is every file under dir, with what it holds.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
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
		out[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// traceFiles are a recording's files that aren't captures.
func traceFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for path, data := range files(t, dir) {
		if !strings.Contains(path, string(filepath.Separator)+"captures"+string(filepath.Separator)) {
			out[path] = data
		}
	}
	return out
}

// pollUntil waits, up to a deadline, for cond: for a page's own work that nothing
// but the page's signal to the site marks as done.
func pollUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(10 * time.Millisecond)
	}
}
