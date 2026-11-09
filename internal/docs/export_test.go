package docs

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
)

// WithEngine makes a Client run engine in place of the staged Node, for tests.
func WithEngine(o Options, engine func(staged, call string) ([]string, []string)) Options {
	o.engine = engine
	return o
}

var CheckPackage = checkPackage

// Engine runs the engine script itself, for tests of what it does with no
// worker around it.
var EngineScript = engineScript

// ViewOf makes a view in this process, as the worker does after its check.
func ViewOf(data []byte, name string, offset int) (*View, error) {
	format, ok := FormatOf(name)
	if !ok {
		return nil, errorf(Invalid, "not a document")
	}
	pkg, err := checkPackage(data, format, io.Discard)
	if err != nil {
		return nil, err
	}
	parts, err := newPartReader(data)
	if err != nil {
		return nil, err
	}
	return buildView(name, format, HashOf(data), pkg, parts, offset)
}

// ViewPages is every page of a document's view, made in this process from one
// parse, as reading the pages in turn would give them.
func ViewPages(data []byte, name string) ([]*View, error) {
	format, _ := FormatOf(name)
	pkg, err := checkPackage(data, format, io.Discard)
	if err != nil {
		return nil, err
	}
	parts, err := newPartReader(data)
	if err != nil {
		return nil, err
	}
	d, err := makeDocument(name, format, HashOf(data), pkg, parts)
	if err != nil {
		return nil, err
	}
	var out []*View
	for off := 0; ; {
		v, err := d.page(off)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		if v.Next == 0 {
			return out, nil
		}
		off = v.Next
	}
}

// FitImage is a page's picture as a model takes it.
var FitImage = fitImage

// WaitDrawn waits until s has no drawn checks queued or running.
func WaitDrawn(s *Service) {
	s.drawn.mu.Lock()
	s.drawn.init()
	running, idle := s.drawn.running, s.drawn.idle
	s.drawn.mu.Unlock()
	if running {
		<-idle
	}
}

// SetMemoryBudget gives a Stage a budget of n bytes in place of the default.
func SetMemoryBudget(s *Stage, n int64) {
	s.budgetOnce.Do(func() {})
	s.budget = newBudget(n)
}

// OCRLoaded says whether TeleOCR's server is running for a probe.
func OCRLoaded(p OCRProbe) bool {
	r, _ := p.runner()
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc == nil {
		return false
	}
	select {
	case <-r.proc.done:
		return false
	default:
		return true
	}
}

// StampOCRFiles records the model files in dir as checked, as Fetch does, so a
// test can stand in sparse files of the pinned sizes for them.
func StampOCRFiles(t interface{ Fatal(...any) }, dir string) {
	var rec []verifiedFile
	for _, f := range TeleOCR.Files {
		fi, err := os.Stat(filepath.Join(dir, f.Name))
		if err != nil {
			t.Fatal(err)
		}
		rec = append(rec, verifiedFile{Name: f.Name, Size: f.Size, SHA256: f.SHA256, ModTime: fi.ModTime().UnixNano()})
	}
	data, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(dir, verifiedName), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// LayoutLabels is the labels of the blocks a layout names, in order.
func LayoutLabels(s string) []string {
	var out []string
	for _, b := range parseLayout(s) {
		out = append(out, b.label)
	}
	return out
}

var (
	OTSLRows    = otslRows
	Resize      = resize
	LoadFailure = loadFailure
)
