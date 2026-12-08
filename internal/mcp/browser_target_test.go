package mcp

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A page that points a form, a link or a submit button at another site while a
// person is asked about the step: the step is refused when it runs, as it would send
// somewhere the person wasn't shown, and nothing reaches either site.
func TestAStepWhoseTargetChangedAfterApprovalIsRefused(t *testing.T) {
	for _, c := range []struct{ name, path, role, label string }{
		{"a form's action", "/swap-form", "button", "Send"},
		{"a link's address", "/swap-link", "link", "Next"},
		{"a button's formaction", "/swap-button", "button", "Send"},
		{"a form with a field named action", "/swap-named", "button", "Send"},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			l.gate.before = func(event.ApprovalRequest) {
				site.flip.Store(true)
				site.await(t, "swapped")
			}
			out := l.text("browser_click", map[string]any{"ref": ref(t, read, c.role, c.label)})
			if l.gate.count() != 1 {
				t.Fatalf("the click wasn't asked about: %s", out)
			}
			if asked := l.gate.last(); asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != "" {
				t.Errorf("the person was shown another site: %+v", asked.Subject.Consequence)
			}
			if !strings.Contains(out, "sends to changed after this step was approved") {
				t.Errorf("click: %s", out)
			}
			l.gate.before = nil
			l.passedBy(t, site, "swap-settled")
			if hits := site.hits(); len(hits) != 0 {
				t.Errorf("reached a site: %v", hits)
			}
		})
	}
}

// Typing that ends with Enter submits the form with its default button, so a page that
// points that button somewhere else while a person is asked, or points the form
// somewhere else as the text goes in, has Enter refused, and nothing is sent.
func TestATypeThatSubmitsIsRefusedWhenItsTargetChanges(t *testing.T) {
	for _, c := range []struct {
		name, path, want string
		flip             bool
	}{
		{"the default button's formaction, while asked", "/swap-type", "sends to changed after this step was approved", true},
		{"the form's action, as the text goes in", "/swap-on-input", "Enter wasn't pressed", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := boundarySite(t)
			l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
			l.text("browser_navigate", map[string]any{"url": site.url(c.path)})
			read := l.text("browser_read", map[string]any{})
			if c.flip {
				l.gate.before = func(event.ApprovalRequest) {
					site.flip.Store(true)
					site.await(t, "swapped")
				}
			}
			out := l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Query"), "text": "hello", "submit": true})
			if l.gate.count() != 1 {
				t.Fatalf("the typing wasn't asked about: %s", out)
			}
			if asked := l.gate.last(); asked.Subject.Consequence == nil || asked.Subject.Consequence.SendsTo != "" {
				t.Errorf("the person was shown another site: %+v", asked.Subject.Consequence)
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("type: %s", out)
			}
			if !c.flip {
				site.await(t, "swapped")
			}
			l.gate.before = nil
			l.passedBy(t, site, "swap-settled")
			if hits := site.hits(); len(hits) != 0 {
				t.Errorf("reached a site: %v", hits)
			}
		})
	}
}
