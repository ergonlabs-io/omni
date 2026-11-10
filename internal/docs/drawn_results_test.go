package docs

import "testing"

// DrawnResults shows what the check found and nothing it still means to: no
// page is pending or unchecked, and an unseen file has none.
func TestDrawnResultsAreOnlyWhatWasFound(t *testing.T) {
	var s Service
	s.drawn.mu.Lock()
	s.drawn.init()
	s.store("sha256:a", []int{2, 1}, compared{hash: "sha256:a", checks: []DrawnCheck{{Page: 1, Lines: 3}}})
	s.drawn.pending["sha256:a"] = map[int]bool{5: true}
	s.drawn.mu.Unlock()

	got := s.DrawnResults("sha256:a")
	if got == nil || got.Hash != "sha256:a" || len(got.Checks) != 2 || got.Checks[0].Page != 1 || got.Checks[1].Page != 2 ||
		got.Checks[1].Failed == "" || len(got.Pending) != 0 || got.Auto || got.Off != "" {
		t.Fatalf("results: %+v", got)
	}
	if s.DrawnResults("sha256:b") != nil {
		t.Fatal("results for a file never checked")
	}
	frozen := s.FrozenDrawn()
	s.drawn.mu.Lock()
	s.store("sha256:c", []int{1}, compared{hash: "sha256:c", checks: []DrawnCheck{{Page: 1}}})
	s.drawn.mu.Unlock()
	if f := frozen("sha256:a"); f == nil || len(f.Checks) != 2 || frozen("sha256:c") != nil {
		t.Fatalf("frozen: %+v", f)
	}
}
