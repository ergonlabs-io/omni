package tools

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// With is written field by field, so a field added to Env must be added there too, or
// a wrapper that passes its own sink and gate on drops it. This list fails first.
func TestWithCopiesEveryField(t *testing.T) {
	var got []string
	for f := range reflect.TypeFor[Env]().Fields() {
		got = append(got, f.Name)
	}
	want := []string{"Turn", "Workspace", "Sandbox", "Sink", "Gate", "Policy", "Images", "Captures", "Secrets", "Documents", "Shown", "Tainted", "Withheld"}
	if !slices.Equal(got, want) {
		t.Fatalf("Env's fields are %v; copy the new one in With, then list it here", got)
	}
	e := Env{Turn: "t", Workspace: "w", Images: &ImageStore{}, Captures: &CaptureStore{}, Secrets: &Secrets{}, Shown: &Shown{}, Tainted: func(context.Context) bool { return true }, Withheld: func(event.ApprovalRequest) error { return ErrFullAfterNo }}
	w := e.With(nil, nil)
	if w.Turn != e.Turn || w.Workspace != e.Workspace || w.Images != e.Images || w.Captures != e.Captures || w.Secrets != e.Secrets || w.Shown != e.Shown || w.Tainted == nil || !w.Tainted(context.Background()) || w.Withheld == nil || w.Withheld(event.ApprovalRequest{}) == nil {
		t.Fatalf("With dropped a field: %+v", w)
	}
}
