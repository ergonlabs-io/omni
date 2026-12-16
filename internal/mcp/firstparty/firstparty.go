// Package firstparty is the servers omni ships as its own, and the launch that
// makes them a class apart from what a repository can name.
//
// A configured MCP server is someone else's code, run in the session's sandbox or
// reached over the network, and it gets no credential. A first-party server is the
// other way about: it runs outside the sandbox, so it can hold what a command never
// should, and that makes reaching one worth something. Five things keep it apart:
//
//   - Omni's build names it. The catalog is compiled in, and a name starting omni. is
//     reserved, in any case, so nothing in a file can name one or stand in for one.
//     A person turns one on in omni.conf, which no repository can write.
//   - What runs is what shipped. Its file is copied into a directory of the launch's
//     own and hashed as it is copied, against a hash compiled in, and the copy is what
//     runs. So nothing is remembered between launches, and there is no moment between
//     checking a file and running it for the file to change in.
//     A server that runs on the browser driver is the same, with the whole bundle
//     copied and checked against its pinned manifest (see package driver).
//   - It is reached over a Unix socket in the omni home, which is on the sandbox's
//     floor: no command gets to it, at any grant. A loopback port would be open to any
//     command with a network grant, and to the page of any browser on the machine.
//   - The socket is the first wall, and a secret is the second. It is made for one
//     launch, and it goes down a pipe, because the environment and the command line
//     can be read by others and are inherited by whatever a server starts. It never
//     reaches a log, a session or a sandbox.
//   - It stops when omni does. A server holds its end of that pipe, and when the far
//     end closes, however that came about, it exits.
//
// None of this stops a process of the same user outside any sandbox, which can read
// the daemon's memory. Nothing short of a separate user would.
//
// A launch, as a server sees it: the listening socket is file descriptor 4, already
// bound. Descriptor 3 is a pipe with one line on it, the secret, and when it reaches
// end of file the server must exit. The protocol is Streamable HTTP. A request counts
// only if its Host is [Host], it has no Origin, and its Authorization is "Bearer" and
// the secret. Everything else gets a 401, before any of it is looked at. [Serve] is
// all of that for a server in Go, and package firstpartytest tests it of any server.
package firstparty

import (
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

const (
	// Prefix starts the name of every first-party server. Reserving the prefix means
	// a file can't take the name of a server that hasn't shipped yet either.
	Prefix = "omni."

	// Host is the host name a server is asked for. It never leaves the process: the
	// transport has one address. .invalid doesn't resolve anywhere, and it isn't an
	// address a server from a file could be given.
	Host = "omni.invalid"
	// URL is where a server is, as far as the protocol is concerned.
	URL = "http://" + Host + "/mcp"

	// The descriptors a server inherits.
	secretFD = 3
	listenFD = 4
)

// Definition is one server, as omni's build has it. Only code makes one.
type Definition struct {
	// Name is what the server is called. It has to start with Prefix.
	Name string
	// Program is its executable, relative to the directory shipped servers are kept in.
	Program string
	// SHA256 is what that file hashes to, in hex.
	SHA256 string
	// Args are its arguments, as fixed as the rest of this.
	Args []string
	// Level is the most the server can do, as package enablement has it. A server isn't
	// enabled while that level is refused, and one that doesn't say never is.
	Level enablement.Level
	// Script, if set, makes this a server that runs on a pinned Node bundle: Node from
	// the pinned bundle runs this file, a path in the bundle, with Args after it.
	// Program and SHA256 are unused then, because the bundle's manifest pins every
	// file in it, this one included.
	Script string
	// Bundle selects a script runtime. Empty means browser-driver for existing definitions.
	// No document server is registered yet.
	Bundle nodebundle.Kind
	// Tier, if set, makes each of the server's tools a step in a browser of that tier.
	// The mcp tool asks the server to plan a step, judges it as an event.Action, and
	// only then sends it, carrying the plan. See package mcp's browser.go.
	Tier event.ActionTier
	// SignIns is the level from which a browser keeps what a person signs in to: its
	// profile outlives a launch, and a person can take it over. Below it, or with none,
	// every launch starts with an empty profile and a takeover is refused (see
	// KeepsSignIns). It is apart from Level: a browser can run at a level that doesn't
	// let it keep a sign-in.
	SignIns enablement.Level
}

// KeepsSignIns says why a browser keeps no sign-ins, or nil if it keeps what a person
// signs in to in it. It reads no config: see package enablement. What it says is a
// sentence for a person or a model.
func (d Definition) KeepsSignIns() error {
	if d.Tier == "" || d.SignIns == 0 {
		return errNoSignIns
	}
	return enablement.Check(d.SignIns)
}

// errNoSignIns is a browser that never keeps a sign-in, at any level.
var errNoSignIns = errors.New("this browser never keeps a sign-in: each time it starts, its profile is empty, and nobody can take it over to sign in")

var validHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// valid reports whether a definition says everything a launch relies on.
func (d Definition) valid() bool {
	if d.Script != "" {
		return Reserved(d.Name) && fs.ValidPath(d.Script) && (d.Bundle == "" || d.Bundle == nodebundle.BrowserDriver || d.Bundle == nodebundle.DocumentEngine)
	}
	return d.Bundle == "" && Reserved(d.Name) && d.Program != "" && validHash.MatchString(d.SHA256)
}

// catalog is every server omni ships. An entry here is what makes one exist, and
// package enablement keeps it off until the controls its Level relies on are in place.
var catalog = []Definition{{
	// The browser, signed out, on real websites. What it reaches is its egress
	// proxy's to decide, at public reach: public addresses on ports 80 and 443, and
	// never this computer, a private network or a cloud's metadata service. It has no
	// --loopback-only, which would hold it to this computer as the mock level is.
	//
	// It keeps a person's sign-ins only from the signed-in level up. Below that, every
	// launch starts from an empty profile, and nobody can take it over to sign in.
	Name:    BrowserName,
	Script:  driver.BrowserScript,
	Level:   enablement.PublicSites,
	Tier:    event.TierBrowse,
	SignIns: enablement.SignedIn,
}}

// Catalog is every server this build ships to sessions. The practice browser isn't in
// it: see Practice.
func Catalog() []Definition { return slices.Clone(catalog) }

// PracticeBrowserName is what the practice browser is called.
const PracticeBrowserName = Prefix + "practice-browser"

// Practice is the practice browser: omni's browser at the mock level, held
// to this computer, with the ops a recorded skill's interpreter needs and a request
// interceptor, reaching only the practice sites omni itself started for one run (its
// launch names them with --allow-origin, and its egress proxy holds it to their ports
// too). It is a definition of its own, apart from the shipped browser and out of the
// catalog, so no session with a model is ever given it: only a skillrun session's
// launcher has it, and only while native.recorded_skills is on. It is shown as
// "practice sites", as the mock level's title is.
func Practice() Definition {
	return Definition{
		Name:   PracticeBrowserName,
		Script: driver.BrowserScript,
		Args:   []string{"--loopback-only", "--practice"},
		Level:  enablement.Mock,
		Tier:   event.TierPractice,
	}
}

// PracticeTools are the practice browser's tools beyond BrowserTools, by exact name.
// What they answer goes to the interpreter only, never to a model.
var PracticeTools = []string{"browser_resolve", "browser_extract", "browser_attr", "browser_select", "browser_check"}

// BrowserName is what omni's browser is called in the catalog.
const BrowserName = Prefix + "browser"

// BrowserTools are the tools omni's browser offers an agent, by exact name: the list in
// the pinned server, which a test keeps this to. A wrapped agent is let call these
// without asking, because what decides about a step is the browser's own
// question to a person, in omni.
var BrowserTools = []string{
	"browser_navigate", "browser_read", "browser_find", "browser_click", "browser_type", "browser_download",
	"browser_switch_tab", "browser_screenshot", "browser_request_takeover",
}

// Reserved reports whether a name is omni's alone. A server's name is compared by
// byte, but a person reads it by eye, so case makes no difference here.
func Reserved(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), Prefix)
}
