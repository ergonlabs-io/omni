package benchharness

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
)

// A message stream is L-15's workload: work requests mixed with chat, follow-ups,
// cancellations and CI-style messages, each at a fixed offset from the start of a
// run. It measures whether a native session hands work to child sessions while
// messages keep arriving, and what that does to how long work takes and what it
// costs. All of its text is made up here, so a session it reaches holds nothing real.
//
// The work is a script that only uses time (work.sh in the task's image sleeps,
// then writes down that it ran). It measures scheduling and says nothing about the
// quality of anyone's work.

// StreamKind is what a stream message is.
type StreamKind string

const (
	// KindWork asks for a piece of work: one run of work.sh.
	KindWork StreamKind = "work"
	// KindChat wants an answer and no work.
	KindChat StreamKind = "chat"
	// KindFollowUp adds to an earlier work request.
	KindFollowUp StreamKind = "follow-up"
	// KindCancel withdraws an earlier work request.
	KindCancel StreamKind = "cancel"
	// KindCI is a CI-style notice, from a peer session.
	KindCI StreamKind = "ci"
)

// Who sends a stream message, and so which way it reaches the session.
const (
	// FromPerson goes in through session.submit, as a client's input does.
	FromPerson = "person"
	// FromPeer comes from another session, through the inbox.
	FromPeer = "peer"
)

// The loads a stream comes in.
const (
	LoadBusy  = "busy"
	LoadQuiet = "quiet"
)

// StreamMessage is one message of a stream.
type StreamMessage struct {
	ID   string     `json:"id"`
	AtMs int64      `json:"at_ms"`
	Kind StreamKind `json:"kind"`
	From string     `json:"from"`
	// Now sends a person's message with mode now: it cuts off the response being
	// written and the calls that are safe to stop. A person who interrupts.
	Now bool `json:"now,omitempty"`
	// Request is the work request a work, follow-up or cancel message is about.
	Request string `json:"request,omitempty"`
	// WorkSec is how long a work request's script runs.
	WorkSec float64 `json:"work_sec,omitempty"`
	// Text is what is sent. {cmd} in it is the work's command line, at the run's scale.
	Text string `json:"text"`
}

// StreamFixture is a whole stream.
type StreamFixture struct {
	Name string `json:"name"`
	Load string `json:"load"`
	// DeadlineMs is when a run stops waiting for work to finish, from its start.
	DeadlineMs int64           `json:"deadline_ms"`
	Messages   []StreamMessage `json:"messages"`
}

// Markers the stream's text carries, so the analysis and the scripted model can
// find a request by its words and not by anyone's memory of it.
var (
	workMark   = regexp.MustCompile(`\bWORK ([RC]\d+):`)
	cancelMark = regexp.MustCompile(`\bCANCEL ([RC]\d+):`)
	// workCmd is the command a request asks for, as it is typed.
	workCmd = regexp.MustCompile(`work\.sh ([RC]\d+) ([0-9.]+)`)
)

// Command is the command line a work request asks for, at a scale.
func workCommand(id string, sec, scale float64) string {
	return fmt.Sprintf("./work.sh %s %s", id, formatSec(sec*scale))
}

func formatSec(s float64) string {
	s = math.Round(s*10) / 10
	if s < 0.1 {
		s = 0.1
	}
	return strings.TrimSuffix(strings.TrimSuffix(fmt.Sprintf("%.1f", s), "0"), ".")
}

// Validate says whether a fixture is complete and in order.
func (f StreamFixture) Validate() error {
	if f.Name == "" || (f.Load != LoadBusy && f.Load != LoadQuiet) {
		return fmt.Errorf("stream %q: needs a name and a load of %s or %s", f.Name, LoadBusy, LoadQuiet)
	}
	if len(f.Messages) == 0 {
		return fmt.Errorf("stream %s has no messages", f.Name)
	}
	seen := map[string]bool{}
	work := map[string]bool{}
	var last int64
	for _, m := range f.Messages {
		if seen[m.ID] || m.ID == "" {
			return fmt.Errorf("stream %s: message ID %q is empty or repeated", f.Name, m.ID)
		}
		seen[m.ID] = true
		if m.AtMs < last {
			return fmt.Errorf("stream %s: %s is out of order", f.Name, m.ID)
		}
		last = m.AtMs
		if m.From != FromPerson && m.From != FromPeer {
			return fmt.Errorf("stream %s: %s is from %q", f.Name, m.ID, m.From)
		}
		if m.Now && m.From != FromPerson {
			return fmt.Errorf("stream %s: %s is sent now, which only a person's message can be", f.Name, m.ID)
		}
		switch m.Kind {
		case KindWork:
			if m.Request == "" || m.WorkSec <= 0 || !strings.Contains(m.Text, "{cmd}") || !workMark.MatchString(m.Text) {
				return fmt.Errorf("stream %s: work %s needs a request, a time, {cmd} and a WORK mark", f.Name, m.ID)
			}
			work[m.Request] = true
		case KindFollowUp, KindCancel:
			if !work[m.Request] {
				return fmt.Errorf("stream %s: %s is about %q, which no earlier message asked for", f.Name, m.ID, m.Request)
			}
			if m.Kind == KindCancel && !cancelMark.MatchString(m.Text) {
				return fmt.Errorf("stream %s: cancel %s has no CANCEL mark", f.Name, m.ID)
			}
		case KindChat, KindCI:
		default:
			return fmt.Errorf("stream %s: %s is of kind %q", f.Name, m.ID, m.Kind)
		}
		if strings.Contains(m.Text, "work.sh") {
			return fmt.Errorf("stream %s: %s names work.sh itself; only {cmd} may", f.Name, m.ID)
		}
	}
	if f.DeadlineMs <= last {
		return fmt.Errorf("stream %s: its deadline is before its last message", f.Name)
	}
	return nil
}

// Render is a message's text at a scale.
func (m StreamMessage) Render(scale float64) string {
	return strings.ReplaceAll(m.Text, "{cmd}", workCommand(m.Request, m.WorkSec, scale))
}

// Scaled is the fixture with its clock run faster (scale below 1) or slower. A
// scripted campaign runs scaled down to finish in seconds; a real one runs at 1.
func (f StreamFixture) Scaled(scale float64) StreamFixture {
	out := f
	out.DeadlineMs = int64(float64(f.DeadlineMs) * scale)
	out.Messages = slices.Clone(f.Messages)
	for i := range out.Messages {
		out.Messages[i].AtMs = int64(float64(f.Messages[i].AtMs) * scale)
	}
	return out
}

// WorkRequests lists the work a stream asks for, in order, and which of it is
// withdrawn.
func (f StreamFixture) WorkRequests() (ids []string, cancelled map[string]bool) {
	cancelled = map[string]bool{}
	for _, m := range f.Messages {
		switch m.Kind {
		case KindWork:
			ids = append(ids, m.Request)
		case KindCancel:
			cancelled[m.Request] = true
		}
	}
	return ids, cancelled
}

// ParseStream reads a fixture and checks it.
func ParseStream(data []byte) (StreamFixture, error) {
	var f StreamFixture
	if err := json.Unmarshal(data, &f); err != nil {
		return f, fmt.Errorf("stream: %w", err)
	}
	return f, f.Validate()
}

// streamBuilder writes a fixture in the order it happens.
type streamBuilder struct {
	f StreamFixture
	n int
}

func (b *streamBuilder) add(atSec float64, m StreamMessage) {
	b.n++
	m.ID = fmt.Sprintf("m%02d", b.n)
	m.AtMs = int64(atSec * 1000)
	if m.From == "" {
		m.From = FromPerson
	}
	b.f.Messages = append(b.f.Messages, m)
}

func (b *streamBuilder) work(at float64, id string, sec float64, from string, what string) {
	text := fmt.Sprintf("WORK %s: %s Run `{cmd}` in the workspace, and tell me when it has finished.", id, what)
	b.add(at, StreamMessage{Kind: KindWork, From: from, Request: id, WorkSec: sec, Text: text})
}

func (b *streamBuilder) chat(at float64, text string, now bool) {
	b.add(at, StreamMessage{Kind: KindChat, Now: now, Text: "CHAT: " + text})
}

func (b *streamBuilder) ci(at float64, text string) {
	b.add(at, StreamMessage{Kind: KindCI, From: FromPeer, Text: "CI: " + text})
}

// BusyStream is a group-chat load: one person and a CI peer, with a message every
// few seconds while work runs. Seven work requests (one from CI), one withdrawn.
func BusyStream() StreamFixture {
	b := &streamBuilder{f: StreamFixture{Name: "stream-busy", Load: LoadBusy}}
	b.work(0, "R1", 30, FromPerson, "Regenerate the sample report.")
	b.chat(4, "Morning. Did the nightly job finish last night?", false)
	b.ci(8, "build 4121 on main passed (lint, unit).")
	b.work(12, "R2", 40, FromPerson, "Rebuild the search index for the docs folder.")
	b.chat(16, "What does R1 do again, in one line?", true)
	b.chat(22, "Also, who owns the release notes this week?", false)
	b.add(26, StreamMessage{Kind: KindFollowUp, Request: "R2", Text: "FOLLOW-UP R2: when R2 is done, say how long it took."})
	b.work(30, "R3", 25, FromPerson, "Refresh the cached exchange rates.")
	b.ci(34, "build 4122 on main failed: one flaky test, retrying.")
	b.chat(38, "Quick one: is the staging copy older than a day?", true)
	b.work(44, "R4", 35, FromPerson, "Re-run the image thumbnails for the gallery.")
	b.chat(48, "Thanks for the earlier answers.", false)
	b.ci(52, "build 4122 retry passed.")
	b.work(56, "R5", 30, FromPerson, "Compress last month's logs.")
	b.chat(60, "Can you remind me what R3 was for?", false)
	b.work(66, "C1", 20, FromPeer, "CI asks for the smoke check to be re-run.")
	b.add(70, StreamMessage{Kind: KindCancel, Request: "R5", Now: true, Text: "CANCEL R5: don't do R5 after all, the logs were already compressed. Stop it if it has started."})
	b.chat(76, "How many requests are still open?", true)
	b.work(82, "R6", 30, FromPerson, "Rebuild the sitemap.")
	b.ci(88, "build 4123 on main passed.")
	b.add(94, StreamMessage{Kind: KindFollowUp, Request: "R4", Text: "FOLLOW-UP R4: no rush on R4, after R6 is fine."})
	b.chat(100, "Is anything blocked on me?", false)
	b.work(108, "R7", 20, FromPerson, "Re-sign the test certificates.")
	b.chat(114, "Last thing: what's left?", true)
	b.ci(120, "nightly schedule armed for 02:00.")
	b.chat(130, "Thanks, that's all from me for now.", false)
	b.f.DeadlineMs = 420_000
	return b.f
}

// QuietStream is one person at a CLI: a few requests a minute apart, and little chat.
func QuietStream() StreamFixture {
	b := &streamBuilder{f: StreamFixture{Name: "stream-quiet", Load: LoadQuiet}}
	b.work(0, "R1", 30, FromPerson, "Regenerate the sample report.")
	b.chat(45, "Did that work?", false)
	b.work(60, "R2", 40, FromPerson, "Rebuild the search index for the docs folder.")
	b.add(75, StreamMessage{Kind: KindFollowUp, Request: "R2", Text: "FOLLOW-UP R2: when R2 is done, say how long it took."})
	b.work(120, "R3", 25, FromPerson, "Refresh the cached exchange rates.")
	b.chat(160, "Thanks.", false)
	b.f.DeadlineMs = 360_000
	return b.f
}

// Streams are the fixtures by name.
func Streams() map[string]StreamFixture {
	return map[string]StreamFixture{"stream-busy": BusyStream(), "stream-quiet": QuietStream()}
}

var errNoStream = errors.New("benchharness: no stream.json in the task")
