package breaker

import (
	"fmt"
	"testing"
	"time"
)

func TestMessageLoopWindowAndSubstantiveChanges(t *testing.T) {
	now := time.Now()
	for _, scenario := range []struct {
		name     string
		spacing  time.Duration
		progress bool
		want     bool
	}{
		{"repeated", time.Second, false, true},
		{"outside window", 2 * time.Minute, false, false},
		{"progress", time.Second, true, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var history []ChannelEntry
			for i := range 2 * MessageLoopRounds {
				from, to, text := "a", "b", "confirm"
				if i%2 != 0 {
					from, to, text = to, from, "confirmed"
				}
				if scenario.progress {
					text += fmt.Sprintf(" case %d", i)
				}
				e := ChannelEntry{At: now.Add(time.Duration(i) * scenario.spacing), From: from, To: to, Text: text}
				got := MessageLoop(history, e, time.Time{}, MessageLoopRounds)
				if want := scenario.want && i == 2*MessageLoopRounds-1; got != want {
					t.Fatalf("message %d: loop %v, want %v", i, got, want)
				}
				history = append(history, e)
			}
		})
	}
}

func TestMessageFingerprintNormalizesVolatileFieldsButKeepsMeaning(t *testing.T) {
	a := "Confirmed at 2026-11-06T12:34:01.123Z request_id=req_123 msg_456 03b31a77-1234-4567-8abc-123456789012"
	b := " CONFIRMED at 2026-11-07T01:23:45Z request_id=req_999 msg_987 41cc204d-9999-4567-8abc-987654321098 "
	if messageFingerprint(a) != messageFingerprint(b) {
		t.Fatalf("%s != %s", messageFingerprint(a), messageFingerprint(b))
	}
	a = `{"message_id":"opaqueFirst","timestamp":1730000000,"text":"Confirm"}`
	b = `{"message_id":"opaqueSecond","timestamp":1741111111,"text":"Confirm"}`
	if messageFingerprint(a) != messageFingerprint(b) {
		t.Fatalf("JSON volatile fields: %s != %s", messageFingerprint(a), messageFingerprint(b))
	}
	if messageFingerprint("case 1 step-1") == messageFingerprint("case 2 step-2") {
		t.Fatal("substantive numbers were normalized")
	}
	if ChannelID("a", "b") != ChannelID("b", "a") {
		t.Fatal("directions have separate budgets")
	}
}
