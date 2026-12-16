package tools

import "testing"

// Only one plain new command can run unasked, read exactly as a person would be
// shown it.
func TestUnaskedBashIsOnlyAPlainCommand(t *testing.T) {
	for input, want := range map[string]bool{
		`{"command":"ls"}`:                      true,
		`{"command":"ls","timeout_ms":1000}`:    true,
		`{"command":"  "}`:                      false,
		`{}`:                                    false,
		`{"command":"ls","ask_person":true}`:    false,
		`{"command":"ls","background":true}`:    false,
		`{"command":"ls","watch":"x"}`:          false,
		`{"command":"ls","tty":true}`:           false,
		`{"command":"ls","escalate":"network"}`: false,
		`{"command":"ls","justification":"x"}`:  false,
		`{"task":"t1","stdin":"x"}`:             false,
		`{"command":"ls","task":"t1"}`:          false,
		`{"command":"ls","offset":0}`:           false,
		`{"command":"ls","Command":"rm -rf x"}`: false,
		`{"command":"ls","command":"rm -rf x"}`: false,
		`{"command":"ls","unasked":true}`:       false,
		`["ls"]`:                                false,
	} {
		if got := UnaskedBash([]byte(input)); got != want {
			t.Errorf("%s: %v", input, got)
		}
	}
}
