package api

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// The capabilities a daemon can name in daemon.hello. Each is a feature that a
// daemon may or may not serve, by how it was started; a client hides what isn't
// named. Like every enum here they are open: a client skips one it doesn't know.
const (
	CapSessions    = "sessions"
	CapApprovals   = "approvals"
	CapTasks       = "tasks"
	CapRoster      = "roster"
	CapEscalations = "escalations"
	CapAttachments = "attachments"
	CapNative      = "native"
	CapWrapped     = "wrapped"
	CapBrowser     = "browser"
	CapDocuments   = "documents"
	CapSchedules   = "schedules"
	CapMemory      = "memory"
	CapMCPAuth     = "mcpAuth"

	// Experimental: outside the 1.0 promise, and not part of the first launch.
	CapPeers    = "peers"    // paired devices, the relay and remote control
	CapSharing  = "sharing"  // named local clients and what is shared with them
	CapSkills   = "skills"   // recorded skills
	CapChannels = "channels" // project channels and their subscriptions
)

// feature is one capability: whether this daemon serves it, and which methods
// belong to it. A method of a feature the daemon doesn't serve is left out of
// daemon.methods, and dispatch refuses it with CodeUnavailable.
type feature struct {
	name         string
	experimental bool
	served       func(Config) bool
	// missing is what a refusal says when the feature, or a part of it, isn't there.
	missing string
	// namespaces are method name prefixes, each ending in a dot; methods are whole
	// names.
	namespaces []string
	methods    []string
}

func always(Config) bool { return true }

var features = []feature{
	{name: CapSessions, served: always},
	{name: CapApprovals, served: always},
	{name: CapTasks, served: always},
	{name: CapRoster, served: always},
	{name: CapEscalations, served: always},
	{name: CapAttachments, missing: "this daemon can't take attachments", served: func(c Config) bool { return c.Artifacts != nil }, namespaces: []string{"artifact."}},
	{name: CapNative, missing: "this daemon doesn't run native sessions", served: func(c Config) bool { return c.Native != nil }},
	{name: CapWrapped, missing: "this daemon can't start Claude Code or Codex", served: func(c Config) bool { return c.Wrapped != nil }},
	{name: CapBrowser, missing: "this daemon has no browser", served: func(c Config) bool { return c.Browsers != nil }, namespaces: []string{"browser."}},
	{name: CapDocuments, missing: "this daemon can't open documents", served: func(c Config) bool {
		_, ok := c.Native.(DocumentPages)
		return ok
	}, namespaces: []string{"document."}},
	{name: CapSchedules, missing: "this daemon keeps no schedules", served: func(c Config) bool { return c.Schedules != nil }, namespaces: []string{"schedule."}},
	{name: CapMemory, missing: "this daemon keeps no memory", served: func(c Config) bool { return c.Memory != nil }, namespaces: []string{"memory."}},
	{name: CapMCPAuth, missing: "this daemon doesn't keep MCP sign-ins", served: func(c Config) bool { return c.MCPAuth != nil }, namespaces: []string{"mcpAuth."}},

	{name: CapPeers, experimental: true, missing: "this daemon has no relay connections: list relays in omni.conf's [relay] urls and restart it", served: func(c Config) bool {
		return c.Peers != nil || c.Links != nil || c.PeerControl != nil
	}, namespaces: []string{"peer.", "remote."}},
	{name: CapSharing, experimental: true, missing: "this daemon doesn't share sessions with named clients", served: func(c Config) bool {
		return c.SharingClients != nil || c.SharingPeer != nil
	}, namespaces: []string{"client."}, methods: []string{"session.sharing"}},
	{name: CapSkills, experimental: true, missing: "recorded skills aren't available in this daemon", served: func(c Config) bool {
		return c.Skills != nil || c.Recordings != nil || c.Generator != nil
	}, namespaces: []string{"skill."}},
	{name: CapChannels, experimental: true, missing: "this daemon has no project channels", served: func(c Config) bool {
		return c.ProjectArtifacts != nil
	}, namespaces: []string{"channel.", "subscription."}},
}

// featureOf is the feature a method belongs to, or nil for one every daemon serves.
func featureOf(name string) *feature {
	for i := range features {
		f := &features[i]
		if slices.Contains(f.methods, name) {
			return f
		}
		for _, ns := range f.namespaces {
			if strings.HasPrefix(name, ns) {
				return f
			}
		}
	}
	return nil
}

// experimentalNotifications are the notifications outside the 1.0 promise.
var experimentalNotifications = map[string]bool{
	NotifyRemoteClosed: true,
}

// stability is a method's, for daemon.methods and the schema.
func stability(name string) string {
	if f := featureOf(name); f != nil && f.experimental {
		return StabilityExperimental
	}
	return StabilityStable
}

// notServed refuses something this daemon wasn't started to do.
func notServed(sentence string) error {
	return fail(rpcServerError, CodeUnavailable, "%s", sentence)
}

// unavailable is notServed with a feature's own sentence.
func unavailable(name string) error {
	i := slices.IndexFunc(features, func(f feature) bool { return f.name == name })
	return notServed(features[i].missing)
}

// capabilities is what this daemon serves, sorted.
func (s *Server) capabilities() []string {
	out := []string{}
	for _, f := range features {
		if f.served(s.cfg) {
			out = append(out, f.name)
		}
	}
	slices.Sort(out)
	return out
}

// methodName is the one naming style: a singular namespace, then lowerCamel
// segments, dotted. A namespace that ends in "s" is plural, and isn't allowed.
var methodName = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*(\.[a-z][a-zA-Z0-9]*)+$`)

// badMethodName says what is wrong with a method's name, or "" if nothing is.
func badMethodName(name string) string {
	if !methodName.MatchString(name) {
		return "not dotted lowerCamel segments"
	}
	ns, _, _ := strings.Cut(name, ".")
	if strings.HasSuffix(ns, "s") {
		return "a plural namespace"
	}
	return ""
}

// daemon.methods reads the method table, so it joins it once the table is made.
func init() {
	m := listing(def("daemon.methods", grantObserve, (*call).daemonMethods))
	checkScope(m)
	methodTable[m.name] = m
}

// daemonMethods answers daemon.methods.
func (c *call) daemonMethods(Empty) (MethodsResult, error) {
	served := map[string]bool{}
	for _, f := range features {
		served[f.name] = f.served(c.s.cfg)
	}
	out := MethodsResult{Methods: []MethodInfo{}}
	for _, name := range slices.Sorted(maps.Keys(methodTable)) {
		if f := featureOf(name); f != nil && !served[f.name] {
			continue
		}
		m := methodTable[name]
		out.Methods = append(out.Methods, MethodInfo{
			Name:      name,
			Stability: stability(name),
			Allowed:   c.c.mayCall(m),
		})
	}
	return out, nil
}

// mayCall says a call to m can get through dispatch on this connection: what
// daemon.methods reports. For a named client or a paired device, a call about a
// session or in a project also needs that one shared with it, which dispatch asks
// per call; mayCall says some session or project shared at the right level would
// let it through. A named client's level is the one it said hello at.
func (c *conn) mayCall(m method) bool {
	if !c.scoped() {
		return m.grant == "" || c.may(m.grant)
	}
	if c.remote != nil && (!slices.Contains(c.remote.Grants, m.grant) || !c.may(m.grant)) {
		return false
	}
	switch m.scope {
	case scopeListing:
		return true
	case scopeOwner:
		return false
	}
	if !c.shareable() {
		return false
	}
	if m.anySession {
		return true
	}
	if m.control {
		return c.may(grantManage)
	}
	return c.may(m.grant)
}
