//go:build !darwin && !omni_contract

package personprompt

import "context"

// Available reports whether Ask can show a prompt here. Elsewhere there is no prompt
// sound enough to rely on: desktops' dialog tools differ, may be missing, and can
// often be answered by any program running as the person. So there a yes that needs
// a person is a terminal's, as the terminal rule has it.
func Available() bool { return false }

// Ask has no prompt to show here.
func Ask(context.Context, string) (bool, error) { return false, ErrUnavailable }

// Measure has no dialog to measure here.
func Measure(context.Context, string) (int, int, error) { return 0, 0, ErrUnavailable }
