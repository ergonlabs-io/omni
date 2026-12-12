//go:build !darwin && !omni_contract

package personprompt

import (
	"context"
	"testing"
)

// Where there is no dialog sound enough to rely on, there is none: a yes that needs a
// person comes from a terminal.
func TestThereIsNoPromptOffMacOS(t *testing.T) {
	if Available() {
		t.Fatal("a prompt is offered")
	}
	if yes, err := Ask(context.Background(), "x"); yes || err != ErrUnavailable {
		t.Fatalf("Ask = %v, %v", yes, err)
	}
}
