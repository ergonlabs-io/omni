package loop

import (
	"bytes"
	"testing"
)

// An answer cut short by a full context window stands, and the session compacts so
// that what comes next has room.
func TestAFilledContextCompacts(t *testing.T) {
	t.Parallel()
	cut := bytes.Replace(anthropicStream(text("half an ans")), []byte(`"end_turn"`), []byte(`"model_context_window_exceeded"`), 1)
	b := compactingBench(t,
		serve(withUsage(anthropicStream(call("c1", "big", `{}`)), 100)),
		serve(withUsage(cut, 100)),
		serve(anthropicStream(text(goodSummary))),
	)
	b.say("go")
	stop := b.startWith(b.session(), big(4000))
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if got := ends(entries); got[0] != NoticeTurnCompleted {
		t.Fatalf("turn ended %v\n%s", got, dump(entries))
	}
	if len(compactions(entries)) != 1 {
		t.Fatalf("compactions = %+v\n%s", compactions(entries), dump(entries))
	}
}
