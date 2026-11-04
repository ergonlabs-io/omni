// Package bridge is how a wrapped agent takes part: the MCP server omni adds to a
// Claude Code or Codex session at launch, which lets it message other sessions and
// read its inbox without any change to the official binary.
//
// There is one server, in the daemon, and it is all deterministic code. The agent
// reaches it through a relay: the agent starts `omni bridge <ticket>` as an ordinary
// stdio server, and that passes lines to a Unix socket and back, deciding nothing.
//
// Who is calling comes from the daemon, never from a call. A launch makes a secret,
// keeps it in a ticket file of its own, and tells the daemon only what the secret
// hashes to, on the session's writer socket. A request has to show the secret for the
// session it names, so the session it speaks for is one it was given, and nothing in
// a tool's arguments has a say. A ticket's path goes on the agent's command line, and
// the secret never does: it stays out of the agent's environment too, which a
// repository's own MCP servers and hooks inherit, and out of every log.
//
// That stops anything that can only write a file in a repository. A server declared
// there can't name a ticket, as its directory is random, and it can't take the
// bridge's place either, as the bridge's name is random for each launch too. Running
// as the same user outside any sandbox is another matter: such a process can read a
// ticket, as it can reach the daemon's own socket. Nothing short of a separate user
// or a sandbox stops that.
//
// The bridge is off until a person turns it on for a session or a project, and a launch
// with it on is checked before anything starts (D25, D32): see [Gate].
package bridge

import "errors"

// ErrShut is why nothing can use the bridge, when something has shut it.
var ErrShut = errors.New("the bridge can't be turned on: omni can't launch a session safely with it")

// Gate says whether the bridge may run at all, and everything that could start it asks.
// It reads nothing a person or a repository can set, on purpose: no config key,
// environment variable or -c value has a say here. What the controls need is there
// now (policy, taint, the gate in both agents), and each launch is checked on its own
// by cmd/omni's planBridge: it refuses skipped permission checks and full access,
// holds off interactive shells and web search, and fails closed. So the gate is open,
// and a session still has no bridge unless a person asked for it.
//
// It is a variable so that a test can shut it. Nothing else may assign it:
// TestNothingOpensTheGate fails if a file that ships does.
var Gate = open

func open() error { return nil }
