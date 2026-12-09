package loop

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

// A message from another session waits for the running turn to end (see deliver),
// and only a person's steer and a parent's urgent message get into a turn while it
// runs. So that the model isn't working blind to what is waiting, the next request
// after mail arrives says so, in one line: how many, from whom and of what type.
//
// Nothing a sender wrote is in it. Who sent it is the daemon's word (the sender's
// session ID, or what it is to this one), and its type is one of the daemon's own,
// so every word is the daemon's. It goes in as system input, where a steer would go:
// after the latest tool results, before the response's slot, so nothing earlier in
// the request changes and the cache's prefix holds. It is an item on the log like any
// other, so the same log makes the same requests.
//
// It is said again only when something new arrives. A message that interrupts the
// turn anyway, an urgent one, needs no notice, and isn't counted in one.

// waitingItem starts the ID of each notice.
const waitingItem = "context:waiting:"

// noteWaiting logs a notice of the messages waiting, if any have arrived since the
// turn started or since its latest notice. It only looks when follow has seen mail it
// hasn't looked at, so a turn with none costs nothing, and then reads only what is new.
func (s *Session) noteWaiting(turn event.TurnID, n int) error {
	mail := s.mailSeen.Load()
	s.mu.Lock()
	t := s.turn
	if t == nil || t.id != turn || mail <= t.mailNoted {
		s.mu.Unlock()
		return nil
	}
	t.mailNoted = mail
	since := t.seq
	s.mu.Unlock()

	var text string
	var ok bool
	if err := s.look(func(v *view) { text, ok = v.waiting(since) }); err != nil {
		return err
	}
	if !ok {
		return nil
	}
	_, err := s.add(turn, event.ItemID(fmt.Sprintf("%s%s:%d", waitingItem, turn, n)), event.UserMessage{
		Content: []event.Part{{Type: event.PartText, Text: text}},
		Source:  event.SourceSystem,
	})
	return err
}

// waitingNotice is the notice a request should carry, if one is due: something waiting
// arrived after since (where the turn started) and after the turn's latest notice.
func waitingNotice(entries []event.Entry, since uint64) (string, bool) {
	var s steps
	for _, e := range entries {
		s.add(e)
	}
	return s.waiting(since)
}

// waitingText is the notice for what is waiting, if any of it arrived after since.
func waitingText(pending []inbox.Message, since uint64) (string, bool) {
	waiting := slices.DeleteFunc(pending, func(m inbox.Message) bool { return m.Urgent })
	if !slices.ContainsFunc(waiting, func(m inbox.Message) bool { return m.Seq > since }) {
		return "", false
	}
	return renderWaiting(waiting), true
}

// maxWaitingNamed is how many waiting messages a notice names. The rest are counted.
const maxWaitingNamed = 8

func renderWaiting(waiting []inbox.Message) string {
	var b strings.Builder
	if len(waiting) == 1 {
		b.WriteString("1 message waiting: ")
	} else {
		fmt.Fprintf(&b, "%d messages waiting: ", len(waiting))
	}
	for i, m := range waiting {
		if i == maxWaitingNamed {
			fmt.Fprintf(&b, ", and %d more", len(waiting)-i)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s (%s)", waitingFrom(m), waitingType(m.Type))
	}
	b.WriteString(". They are delivered when your turn ends.")
	return b.String()
}

// daemonID is what a sender's ID looks like when the daemon made it. Anything else is
// left out, so that nothing can ride into the notice on a name.
var daemonID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$`)

// waitingFrom names a sender by what it is to this session, and its ID where the
// daemon gave it one.
func waitingFrom(m inbox.Message) string {
	id := ""
	if daemonID.MatchString(m.From) {
		id = m.From
	}
	switch m.Authority {
	case inbox.AuthorityParent:
		return "parent"
	case inbox.AuthorityChild:
		return strings.TrimSpace("child " + id)
	case inbox.AuthorityTask:
		return strings.TrimSpace("task " + id)
	case inbox.AuthoritySchedule, inbox.AuthorityPersonSchedule:
		return "schedule"
	}
	if id == "" {
		return "peer"
	}
	return id
}

// waitingTypes are the types a notice names. The daemon checks a message's type
// before it is posted, so this only guards against a log written some other way.
var waitingTypes = []inbox.Type{
	inbox.Chat, inbox.Ask, inbox.Answer, inbox.Share, inbox.Subscribe, inbox.Notify,
	inbox.ReviewRequest, inbox.ReviewComment, inbox.Result,
}

func waitingType(t string) string {
	if slices.Contains(waitingTypes, inbox.Type(t)) {
		return t
	}
	return "message"
}
