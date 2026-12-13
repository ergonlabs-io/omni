package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ergonlabs-io/omni/internal/convo"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/gate"
)

// A wrapped agent keeps its own conversations, and a launch that resumes one reloads
// everything an earlier run of it took in. Every launch is a new omni session, so
// what that session knows of the conversation comes from here: each launch writes
// down the conversations it holds and whether it was tainted while holding them, and
// one that resumes a conversation starts with the taint of every session that held it.
//
// Which conversations are new, the agent says through its SessionStart hook (and
// Codex's SubagentStart for a child's): startup and clear start one, and resume picks
// an earlier one up. Any conversation omni hears of without a start that says it is
// new counts as resumed. A resumed conversation that an earlier session took
// untrusted content into, or that omni has never seen, taints the session.

// resumeAsk is what a launch's arguments ask of an earlier conversation.
type resumeAsk struct {
	// asked says the agent will load an earlier conversation.
	asked bool
	// id is the conversation it names, "" when it names none omni can read: the last
	// one, or one picked on screen.
	id string
	// fork says the agent loads the conversation into a new one, with an ID of its own.
	fork bool
	// how is the flag or command that asked, for the person.
	how string
}

// resumeOf reads what agent's arguments ask of an earlier conversation.
func resumeOf(agent string, args []string) resumeAsk {
	switch agent {
	case "claude":
		return claudeResume(args)
	case "codex":
		return codexResume(args)
	}
	return resumeAsk{}
}

// claudeResume reads Claude Code's --continue, --resume, --from-pr, --teleport and
// --fork-session. --resume, --from-pr and --teleport take a value only if one follows
// that isn't a flag; what follows --resume may be an ID or words to search by, and
// only an ID some session held is one omni knows. The last flag that resumes is the
// one that counts. Short options run together (-pc, -r<id>) are read as a resume
// omni can't place whenever they hold c or r.
func claudeResume(args []string) resumeAsk {
	var r resumeAsk
	fork := false
	value := func(i *int, v string, has bool) string {
		if !has && *i+1 < len(args) && !strings.HasPrefix(args[*i+1], "-") {
			*i++
			return args[*i]
		}
		return v
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if len(a) > 2 && a[0] == '-' && a[1] != '-' {
			if strings.ContainsAny(a[1:], "cr") {
				r.asked, r.how, r.id = true, "claude "+a, ""
			}
			continue
		}
		name, v, has := strings.Cut(a, "=")
		switch name {
		case "-c", "--continue":
			r.asked, r.how, r.id = true, "claude "+name, ""
		case "-r", "--resume":
			r.asked, r.how, r.id = true, "claude "+name, value(&i, v, has)
		case "--from-pr", "--teleport":
			// A session Claude Code picks, by a pull request or from the web: omni
			// can't tell which it is.
			r.asked, r.how, r.id = true, "claude "+name, ""
			value(&i, v, has)
		case "--fork-session":
			fork = true
		}
	}
	r.fork = r.asked && fork
	return r
}

// codexValueFlags are Codex's options that take a value as the next argument, so
// it isn't read as a command.
var codexValueFlags = []string{
	"-c", "--config", "-m", "--model", "-p", "--profile", "-s", "--sandbox",
	"-a", "--ask-for-approval", "-C", "--cd", "-i", "--image", "--add-dir",
	"--enable", "--disable", "--local-provider", "--output-schema", "-o",
	"--output-last-message", "--color",
}

// codexResume reads `codex resume`, `codex exec resume` and `codex fork`, with a
// conversation's ID or --last, and experimental_resume set with -c. Anything else that
// says resume or fork where omni didn't expect it still counts as a resume omni can't
// place, as a value omni read as a command, or the other way round, mustn't leave a
// resume unseen.
func codexResume(args []string) resumeAsk {
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			name, v, has := strings.Cut(a, "=")
			if !has && slices.Contains(codexValueFlags, a) && i+1 < len(args) {
				i++
				v = args[i]
			}
			if (name == "-c" || name == "--config") && strings.TrimSpace(strings.SplitN(v, "=", 2)[0]) == "experimental_resume" {
				return resumeAsk{asked: true, how: "codex -c experimental_resume"}
			}
			continue
		}
		positional = append(positional, a)
	}
	if len(positional) > 0 && (positional[0] == "exec" || positional[0] == "e") {
		positional = positional[1:]
	}
	if len(positional) > 0 && (positional[0] == "resume" || positional[0] == "fork") {
		r := resumeAsk{asked: true, fork: positional[0] == "fork", how: "codex " + positional[0]}
		if len(positional) > 1 && !slices.Contains(args, "--last") {
			r.id = positional[1]
		}
		return r
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "resume" || a == "fork" {
			return resumeAsk{asked: true, how: "codex " + a}
		}
	}
	return resumeAsk{}
}

// maxChildren is how many children's conversations a launch takes as new on the
// agent's word. Past it, a child's conversation counts as resumed.
const maxChildren = 64

// conversations is a launch's part in the store: the conversations its session has
// held, and the taint they carry in and out.
type conversations struct {
	store   *convo.Store
	agent   string
	host    *api.Host
	session string
	resume  resumeAsk

	mu   sync.Mutex
	held []string
	// untied are the held conversations the store couldn't tie this session to
	// yet. A call from one tries again, and is refused until it can.
	untied map[string]bool
	// marked are the held conversations whose store already says this session
	// was tainted.
	marked map[string]bool
	// children counts the children's conversations taken as new.
	children int
	// forkOpen says the next event may be a forking launch's own start, which is
	// new. Any event closes it, so a start that never reached the gate can't pass
	// its credit to a later one.
	forkOpen bool
	// tainted is set before a taint reaches the log, and read after a conversation is
	// held, so a conversation and a taint at once can't miss each other.
	tainted atomic.Bool
}

// planConversations ties the launch's session to the conversations its agent holds,
// or returns nil when there is no session to tie: with no home or no writer, nothing
// can taint the session either.
func planConversations(home, agent string, args []string, host *api.Host) *conversations {
	if home == "" || host == nil {
		return nil
	}
	c := &conversations{
		store:   convo.Open(filepath.Join(daemon.PathsFor(home).Dir, "conversations")),
		agent:   agent,
		host:    host,
		session: string(host.Session()),
		resume:  resumeOf(agent, args),
		marked:  map[string]bool{},
		untied:  map[string]bool{},
	}
	c.forkOpen = c.resume.fork
	host.BeforeTaint(c.taint)
	return c
}

// atLaunch carries in, before the agent starts, the taint of the conversation its
// arguments resume. Its words go on the terminal as well as the session's log, which
// say so for as long as the session lasts.
func (c *conversations) atLaunch(ctx context.Context) error {
	if c == nil || !c.resume.asked {
		return nil
	}
	r := c.resume
	if r.id == "" {
		return c.mark(ctx, true, "conversation_unknown", taintResumeUnknown,
			fmt.Sprintf("%s resumes a conversation without saying which, so omni can't tell what an earlier run took into it. So this session starts tainted: risky actions need a person's yes", r.how))
	}
	past, err := c.store.Look(c.agent, r.id, c.session)
	switch {
	case err != nil:
		err = c.mark(ctx, true, "conversation_unreadable", taintResumeUnknown,
			fmt.Sprintf("%s resumes a conversation, and omni couldn't read what earlier sessions took into it (%v). So this session starts tainted: risky actions need a person's yes", r.how, err))
	case past.Tainted:
		err = c.mark(ctx, true, "conversation_tainted", taintResumeCarried,
			fmt.Sprintf("%s resumes a conversation that took in untrusted content in an earlier session. So this session starts tainted: risky actions need a person's yes", r.how))
	case !past.Seen:
		err = c.mark(ctx, true, "conversation_unknown", taintResumeUnknown,
			fmt.Sprintf("%s resumes a conversation omni hasn't seen, so omni can't tell what an earlier run took into it. So this session starts tainted: risky actions need a person's yes", r.how))
	}
	if err != nil {
		return err
	}
	if !r.fork {
		// The conversation goes on under its own ID, so what this session takes in
		// goes into it.
		return c.hold(r.id)
	}
	return nil
}

// started is told a conversation the agent says is starting. startup and clear start
// a new one, as does a Codex child's start, up to maxChildren, and the first event
// of a launch that forks, if it is that fork's start, whose source's taint atLaunch
// carried in. compact goes on with one already held. Anything else, resume and an
// in-run fork included, picks up an earlier conversation. If the store can't take it
// in, the conversation is still held, and the next call from it is looked at again,
// and refused until the store ties the session to it and notes any taint.
func (c *conversations) started(ctx context.Context, s gate.Start) {
	if c == nil || s.Conversation == "" {
		return
	}
	c.mu.Lock()
	if slices.Contains(c.held, s.Conversation) {
		c.mu.Unlock()
		return
	}
	isNew := false
	forkOpen := c.forkOpen
	c.forkOpen = false
	switch {
	case s.Subagent:
		// Only Codex says a child has a conversation of its own. Claude Code's
		// children share their parent's.
		if c.agent == "codex" && c.children < maxChildren {
			c.children++
			isNew = true
		}
	case forkOpen && (s.Source == "fork" || s.Source == "startup" || s.Source == "resume" && s.Conversation == c.resume.id):
		isNew = true
	case s.Source == "startup" || s.Source == "clear":
		isNew = true
	}
	c.mu.Unlock()
	_ = c.admit(ctx, s.Conversation, isNew)
}

// seen is told the conversation a tool call comes from, before the call is decided.
// One the launch hasn't taken in, which no start announced, counts as resumed. One it
// holds is looked at again, so a taint another session has since noted against it
// comes in. While the session is tainted, every conversation it holds has to say so
// before a call goes on.
func (c *conversations) seen(ctx context.Context, id string) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	known := slices.Contains(c.held, id)
	c.forkOpen = false
	c.mu.Unlock()
	if id == "" {
		if err := c.mark(ctx, false, "conversation_unnamed", taintResumeUnknown,
			fmt.Sprintf("%s made a tool call without saying which conversation it came from, so omni can't tell what an earlier run took into it. So this session is tainted: risky actions need a person's yes", c.agent)); err != nil {
			return err
		}
	} else if !known {
		if err := c.admit(ctx, id, false); err != nil {
			return err
		}
	} else {
		if !c.tainted.Load() && !c.host.Tainted() {
			if err := c.carry(ctx, id, true); err != nil {
				return err
			}
		}
		if err := c.tie(id); err != nil {
			return err
		}
	}
	if c.tainted.Load() || c.host.Tainted() {
		return c.markHeld()
	}
	return nil
}

// admit takes conversation id in: what an earlier session took into it comes with
// it, and so does one omni has never seen, unless the agent said it is new.
func (c *conversations) admit(ctx context.Context, id string, isNew bool) error {
	if err := c.carry(ctx, id, isNew); err != nil {
		return err
	}
	return c.hold(id)
}

// carry taints the session with what other sessions left of conversation id: their
// taint, or, unless it is new, that there is nothing of it to read.
func (c *conversations) carry(ctx context.Context, id string, isNew bool) error {
	past, err := c.store.Look(c.agent, id, c.session)
	switch {
	case err != nil:
		return c.mark(ctx, false, "conversation_unreadable", taintResumeUnknown,
			fmt.Sprintf("%s is in a conversation, and omni couldn't read what earlier sessions took into it (%v). So this session is tainted: risky actions need a person's yes", c.agent, err))
	case past.Tainted:
		return c.mark(ctx, false, "conversation_tainted", taintResumeCarried,
			fmt.Sprintf("%s is in a conversation that took in untrusted content in an earlier session. So this session is tainted: risky actions need a person's yes", c.agent))
	case !past.Seen && !isNew:
		return c.mark(ctx, false, "conversation_unknown", taintResumeUnknown,
			fmt.Sprintf("%s picked up a conversation omni hasn't seen, so omni can't tell what an earlier run took into it. So this session is tainted: risky actions need a person's yes", c.agent))
	}
	return nil
}

// hold adds conversation id to those the session holds, then ties the session to
// it in the store. If the session is tainted already, the store says so too.
func (c *conversations) hold(id string) error {
	c.mu.Lock()
	if slices.Contains(c.held, id) {
		c.mu.Unlock()
		return nil
	}
	c.held = append(c.held, id)
	c.untied[id] = true
	c.mu.Unlock()
	if err := c.tie(id); err != nil {
		return err
	}
	if c.tainted.Load() || c.host.Tainted() {
		return c.markHeld()
	}
	return nil
}

// tie ties the session to held conversation id in the store, if it isn't yet.
func (c *conversations) tie(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.untied[id] {
		return nil
	}
	if err := c.store.Tie(c.agent, id, c.session); err != nil {
		return err
	}
	delete(c.untied, id)
	return nil
}

// taint is the Host's BeforeTaint: before the session's first taint is in its log,
// every conversation it holds says so. It runs with the writer held, so it doesn't
// ask the Host anything. If the store can't be written now, every tool call tries
// again, and is refused until it can (seen).
func (c *conversations) taint() {
	c.tainted.Store(true)
	if err := c.markHeld(); err != nil {
		errorf("warning: omni couldn't note this session's taint against its conversation, and refuses the agent's tools until it can: %v", err)
	}
}

// noteTaint is the gate's word that a call has just tainted the session: the call
// goes on only once every conversation the session holds says so.
func (c *conversations) noteTaint(context.Context) error {
	if c == nil {
		return nil
	}
	return c.markHeld()
}

// atExit makes one last try at noting the session's taint against its
// conversations, for a taint the store couldn't take while the agent ran.
func (c *conversations) atExit() {
	if c == nil || !c.tainted.Load() && !c.host.Tainted() {
		return
	}
	if err := c.markHeld(); err != nil {
		errorf("warning: omni couldn't note this session's taint against its conversation, so a later resume of it may not carry the taint: %v", err)
	}
}

// markHeld writes the session's taint against each conversation it holds that
// doesn't say so yet.
func (c *conversations) markHeld() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range c.held {
		if c.marked[id] {
			continue
		}
		if err := c.store.Taint(c.agent, id, c.session); err != nil {
			return err
		}
		c.marked[id] = true
	}
	return nil
}

// Taint reasons, as the session's log shows them.
const (
	taintResumeCarried = "an earlier session took untrusted content into the conversation this one resumes"
	taintResumeUnknown = "omni can't tell what earlier sessions took into the conversation this one resumes"
)

// mark taints the session with what a conversation carries in, and says why in
// words on the session's log, and on the terminal before the agent has it.
func (c *conversations) mark(ctx context.Context, terminal bool, code, reason, text string) error {
	if terminal {
		errorf("%s", text)
	}
	if err := c.host.Mark(ctx, reason, "resume"); err != nil {
		return err
	}
	n := event.Notice{Level: "warn", Code: code, Text: text}
	if err := c.host.Notify(ctx, event.ItemID("notice:"+code), n); err != nil {
		errorf("warning: session log: %v", err)
	}
	return nil
}
