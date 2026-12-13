package loop

import (
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestSwitchedInEndsAtAFork(t *testing.T) {
	t.Parallel()
	sw := func(to string) event.Entry {
		return event.Entry{Item: event.Item{Body: event.Notice{Code: NoticeModelSwitched, Switch: &event.ModelSwitch{To: to}}}}
	}
	fork := event.Entry{Item: event.Item{Body: event.Notice{Code: NoticeForked}}}
	cases := []struct {
		entries []event.Entry
		want    string
	}{
		{nil, ""},
		{[]event.Entry{sw("a")}, "a"},
		{[]event.Entry{sw("a"), sw("b")}, "b"},
		{[]event.Entry{sw("a"), fork}, ""},
		{[]event.Entry{sw("a"), fork, sw("c")}, "c"},
		{[]event.Entry{{Item: event.Item{Body: event.Notice{Code: NoticeModelSwitched}}}}, ""}, // no Switch says nothing
	}
	for i, c := range cases {
		if got := SwitchedIn(c.entries); got != c.want {
			t.Errorf("%d: %q, want %q", i, got, c.want)
		}
	}
}
