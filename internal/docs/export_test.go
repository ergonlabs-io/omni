package docs

import "io"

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
