package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

// Probes from the independent browser boundary review (BR-22). Each pins what the
// code does today. Where that is a gap the review found, the test fails once the gap
// is closed, so whoever closes it turns the probe into the regression test by
// flipping the one assertion it names.

// browsingCall logs one browsing call with input, and returns its input as the log has it.
func browsingCall(t *testing.T, input string) string {
	t.Helper()
	sink := &recordingSink{}
	env := Env{Sink: sink, Captures: &CaptureStore{Root: t.TempDir(), Session: "ses_a"}}
	out, _ := json.Marshal("page")
	if _, err := Report(Call{ID: "c1", Name: "mcp", Input: json.RawMessage(input)}, env, CallInfo{Browsing: true}, func() (Result, error) {
		return Result{Output: out, Capture: true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	all, _ := json.Marshal(sink.items)
	return string(all)
}

// BR-22 F4. A browsing call's input is scrubbed of addresses before it's logged
// (BR-15), but event.ScrubJSON looks for a literal "://" first. JSON may escape the
// slashes, which the driver decodes as the same address, so the query, a reset token
// say, reaches the log and every client the log goes to.
func TestBR22AnEscapedAddressKeepsItsQueryInTheLog(t *testing.T) {
	plain := browsingCall(t, `{"server":"omni.browser","tool":"browser_navigate","arguments":{"url":"https://a.example/reset?token=BR22SECRET"}}`)
	if strings.Contains(plain, "BR22SECRET") {
		t.Fatalf("the plain spelling isn't scrubbed either: %s", plain)
	}
	escaped := browsingCall(t, `{"server":"omni.browser","tool":"browser_navigate","arguments":{"url":"https:\/\/a.example\/reset?token=BR22SECRET"}}`)
	// GAP: once fixed, assert the escaped spelling is scrubbed as the plain one is.
	if !strings.Contains(escaped, "BR22SECRET") {
		t.Fatal("BR-22 F4 looks closed: make this the regression test, asserting an escaped address loses its query")
	}
	t.Log("BR-22 F4 (open): an address with JSON-escaped slashes kept its query in the log")
}

// BR-22 F5. What browser_type types is in the call's input, and the input is logged
// as the call starts, before the driver decides anything: a password typed into a
// field the driver later refuses is in the log all the same. Nothing in the log
// path redacts a value that has no credential's shape.
func TestBR22TypedTextIsLoggedVerbatim(t *testing.T) {
	logged := browsingCall(t, `{"server":"omni.browser","tool":"browser_type","arguments":{"ref":"e1","text":"hunter2-br22"}}`)
	// GAP: once fixed, assert the typed text is not in the log.
	if !strings.Contains(logged, "hunter2-br22") {
		t.Fatal("BR-22 F5 looks closed: make this the regression test, asserting typed text never reaches the log")
	}
	t.Log("BR-22 F5 (open): browser_type's text is in the logged call")
}
