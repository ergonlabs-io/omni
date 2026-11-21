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

// BR-22 F4 (closed by BR-43). A browsing call's input is scrubbed of addresses before
// it's logged (BR-15). JSON may escape the slashes, which the driver decodes as the
// same address, so ScrubJSON decodes before it looks, and an escaped address loses its
// query as the plain one does. A scheme-less or non-web address under "url" does too.
func TestBR22AnEscapedAddressKeepsItsQueryInTheLog(t *testing.T) {
	for _, url := range []string{
		`https://a.example/reset?token=BR22SECRET`,
		`https:\/\/a.example\/reset?token=BR22SECRET`,
		`a.example/reset?token=BR22SECRET`,
		`javascript:fetch(1)//BR22SECRET`,
	} {
		logged := browsingCall(t, `{"server":"omni.browser","tool":"browser_navigate","arguments":{"url":"`+url+`"}}`)
		if strings.Contains(logged, "BR22SECRET") {
			t.Errorf("%s kept its secret in the log: %s", url, logged)
		}
	}
}

// BR-22 F5 (closed by BR-44). What browser_type types is in the call's input, which
// is logged as the call starts, before the driver decides anything: a password typed
// into a field the driver later refuses would be in the log all the same. The log
// holds a placeholder with the text's length, never the text.
func TestBR22TypedTextIsLoggedVerbatim(t *testing.T) {
	logged := browsingCall(t, `{"server":"omni.browser","tool":"browser_type","arguments":{"ref":"e1","text":"hunter2-br22"}}`)
	if strings.Contains(logged, "hunter2-br22") {
		t.Fatalf("typed text reached the log: %s", logged)
	}
	if !strings.Contains(logged, `"ref":"e1"`) || !strings.Contains(logged, "12 characters") {
		t.Fatalf("the log lost what the call is: %s", logged)
	}
}
