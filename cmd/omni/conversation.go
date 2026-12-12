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
)

// A wrapped agent keeps its own conversations, and a launch that resumes one reloads
// everything an earlier run of it took in. Every launch is a new omni session, so
// what that session knows of the conversation comes from here: each launch writes
// down the conversations it holds and whether it was tainted while holding them, and
// one that resumes a conversation starts with the taint of every session that held it.
// Where omni can't tell which conversation is being resumed, the session starts
// tainted.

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

// claudeResume reads Claude Code's --continue, --resume, --from-pr and
// --fork-session. --resume and --from-pr take a value only if one follows that isn't
// a flag; what follows --resume may be an ID or words to search by, and only an ID
// some session held is one omni knows.
func claudeResume(args []string) resumeAsk {
	var r resumeAsk
	fork := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		name, value, hasValue := strings.Cut(a, "=")
		switch name {
		case "-c", "--continue":
			r.asked, r.how = true, "claude "+name
		case "-r", "--resume":
			r.asked, r.how = true, "claude "+name
			if !hasValue && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				value, hasValue = args[i+1], true
				i++
			}
			if hasValue {
				r.id = value
			}
		case "--from-pr":
			// The session tied to a pull request: Claude Code picks it, so omni can't
			// tell which it is.
			r.asked, r.how, r.id = true, "claude "+name, ""
			if !hasValue && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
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
// conversation's ID or --last. Anything else that says resume or fork where omni
// didn't expect it still counts as a resume omni can't place, as a value omni read
// as a command, or the other way round, mustn't leave a resume unseen.
func codexResume(args []string) resumeAsk {
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			if !strings.Contains(a, "=") && slices.Contains(codexValueFlags, a) {
				i++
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
	// marked are the held conversations whose store already says this session
	// was tainted.
	marked map[string]bool
	// children are how many children the agent started or took up again and no
	// conversation of theirs has been heard from yet. A child may call from a
	// conversation of its own.
	children int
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
	}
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

// seen is told the conversation a hook call came from, and whether the call starts a
// child or takes one up again. The first conversation a launch hears of is its own,
// new or the one it resumed, unless an earlier session held it. One after it is a
// child's, as many as the agent started, and any other is one the agent switched to
// in the same run: a new one or an earlier one omni can't tell apart, so unless an
// earlier session held it clean, the session is tainted.
func (c *conversations) seen(ctx context.Context, id string, startsChild bool) error {
	if c == nil || id == "" {
		return nil
	}
	c.mu.Lock()
	known, first := slices.Contains(c.held, id), len(c.held) == 0
	if known && startsChild {
		c.children++
	}
	child := !known && !first && c.children > 0
	if child {
		c.children--
	}
	c.mu.Unlock()
	if known {
		return nil
	}
	past, err := c.store.Look(c.agent, id, c.session)
	switch {
	case err != nil:
		err = c.mark(ctx, false, "conversation_unreadable", taintResumeUnknown,
			fmt.Sprintf("%s is in a conversation, and omni couldn't read what earlier sessions took into it (%v). So this session is tainted: risky actions need a person's yes", c.agent, err))
	case past.Tainted:
		err = c.mark(ctx, false, "conversation_tainted", taintResumeCarried,
			fmt.Sprintf("%s is in a conversation that took in untrusted content in an earlier session. So this session is tainted: risky actions need a person's yes", c.agent))
	case !past.Seen && !first && !child:
		err = c.mark(ctx, false, "conversation_switched", taintResumeUnknown,
			fmt.Sprintf("%s moved to another conversation, which may be an earlier one omni hasn't seen. So this session is tainted: risky actions need a person's yes", c.agent))
	}
	if err != nil {
		return err
	}
	return c.hold(id)
}

// hold ties the session to conversation id, and if it is tainted already, says so.
func (c *conversations) hold(id string) error {
	c.mu.Lock()
	if slices.Contains(c.held, id) {
		c.mu.Unlock()
		return nil
	}
	c.held = append(c.held, id)
	c.mu.Unlock()
	if err := c.store.Tie(c.agent, id, c.session); err != nil {
		return err
	}
	if c.tainted.Load() || c.host.Tainted() {
		return c.markHeld()
	}
	return nil
}

// taint is the Host's BeforeTaint: before the session's first taint is in its log,
// every conversation it holds says so. It runs with the writer held, so it doesn't
// ask the Host anything.
func (c *conversations) taint() {
	c.tainted.Store(true)
	if err := c.markHeld(); err != nil {
		// The taint still goes in. What a resume reads would be cleaner than this
		// session, so the person is told.
		errorf("warning: omni couldn't note this session's taint against its conversation, so resuming it later may start clean: %v", err)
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
