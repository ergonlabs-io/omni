package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/skillstore"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Grants, as a client holds them.
const (
	// Dismissing a person’s notifications belongs to the local owner.
	grantEscalationDismiss = "escalation.dismiss"
	grantAll               = "*"
	grantObserve           = "session.observe"
	grantPrompt            = "session.prompt"
	grantManage            = "session.manage"
	grantApproval          = "approval.decide"
	grantTask              = "task.manage"
	// grantMCPAuth is a person's own sign-ins, so nothing but the local owner holds
	// it. A paired phone doesn't get to bind a token to a URL.
	grantMCPAuth = "mcp.auth"
	// grantConfigure is this machine's own setup, so it's for the local owner: a
	// paired phone doesn't get it.
	grantConfigure = "daemon.configure"
	// grantGateway is saying where every prompt goes and handing over a key, so it's
	// apart from grantConfigure and stronger than anything that only drives a session.
	// A key helper is a program the daemon runs as the person running it, outside any
	// sandbox, so whoever holds this can run any command on this machine.
	// Only the local owner holds it, as part of everything: no paired device gets it.
	grantGateway = "gateway.manage"
	// grantSchedule is making a schedule, and resuming or extending one, which are the
	// same act: saying it may run with nobody there.
	grantSchedule = "schedule.manage"
	// grantSchedulePause only takes away, so a paired phone can hold it.
	grantSchedulePause = "schedule.pause"
)

const (
	defaultSessionPage = 100
	maxSessionPage     = 1000
)

// call is one request being handled.
type call struct {
	ctx    context.Context
	s      *Server
	c      *conn
	method string
	after  []func() // run once the reply is on its way
	// later, if set, is the answer, for a call that has to wait for one. The call's
	// own result is dropped, and the connection goes on to its next request.
	later func() (any, error)
}

// maxTaskRead is the most of a task's output one read returns.
const maxTaskRead = 1 << 20

// key is the dedup key of a clientMsgId from this client, for this method. Every ID
// a method derives comes from this, so one method's key can only ever find what
// that method made.
func (c *call) key(clientMsgID string) (string, error) {
	if clientMsgID == "" {
		return "", invalidParams("clientMsgId is required")
	}
	if len(clientMsgID) > maxClientMsgID {
		return "", invalidParams("clientMsgId is over %d bytes", maxClientMsgID)
	}
	return methodKey(c.c.identity, c.method, clientMsgID), nil
}

// fingerprint is what a request asked for, which is how a retry is told from a key
// used for something else. The caller leaves the key itself out of p.
func fingerprint(p any) (string, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16]), nil
}

// method is one entry of the protocol. params and result are what the schema is
// generated from, and they are the types call really uses, so the two can't
// disagree.
type method struct {
	name        string
	grant       string
	beforeHello bool
	// stream says the method starts a stream that only its reply names (a
	// subscription ID the client unsubscribes with), and that flows only once the
	// reply is out (call.after). Sent as a notification, it would get neither, so
	// dispatch refuses it.
	stream bool
	// person says only a person's client may call it, and personWhy why (person.go).
	person    bool
	personWhy string
	// scope is what a named client or a paired device needs for a call to get
	// through; the owner's grants alone decide for the owner (sharing.go).
	scope scope
	// anySession is a scopeInSession method that, with no sessionId, answers only
	// for the sessions the client may see.
	anySession bool
	// control is a scopeInSession method that needs the session shared at control,
	// and from a paired device the manage grant in its pin, whatever its own grant.
	control bool
	// scopeCheck is a further check a scoped call has to pass after its scope's.
	// For a scopeOwner method, it is the refusal to give in place of the plain one.
	scopeCheck func(c *conn, method string, raw json.RawMessage) error
	// changesSharing says a call can change who sees what, so it runs with no
	// scoped call partway through.
	changesSharing bool
	params         reflect.Type
	result         reflect.Type
	call           func(*call, json.RawMessage) (any, error)
}

func def[P, R any](name, grant string, fn func(*call, P) (R, error)) method {
	return method{
		name:   name,
		grant:  grant,
		params: reflect.TypeFor[P](),
		result: reflect.TypeFor[R](),
		call: func(c *call, raw json.RawMessage) (any, error) {
			var p P
			if err := decodeParams(raw, &p); err != nil {
				return nil, err
			}
			return fn(c, p)
		},
	}
}

// decodeParams reads params, and refuses any that lack a field the schema calls
// required. The rule is the one the schema is built from: a field is required
// unless it is omitempty.
func decodeParams(raw json.RawMessage, p any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if err := json.Unmarshal(raw, p); err != nil {
		return invalidParams("%v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return invalidParams("params must be an object")
	}
	t := reflect.TypeOf(p).Elem()
	for i := range t.NumField() {
		name, options, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" || strings.Contains(options, "omitempty") {
			continue
		}
		if v, ok := fields[name]; !ok || string(v) == "null" {
			return invalidParams("%s is required", name)
		}
	}
	return nil
}

var methodTable = func() map[string]method {
	all := []method{
		hello(),
		version(),
		def("daemon.status", grantObserve, (*call).daemonStatus),
		def("daemon.settings", grantConfigure, (*call).daemonSettings),
		needsPerson(personsSetup, def("daemon.setModel", grantConfigure, (*call).daemonSetModel)),
		def("agent.status", grantConfigure, (*call).agentStatus),
		needsPerson(personsSetup, def("agent.link", grantConfigure, (*call).agentLink)),
		def("agent.command", grantConfigure, (*call).agentCommand),
		def("model.list", grantObserve, (*call).modelList),
		def("model.refresh", grantConfigure, (*call).modelRefresh),
		def("gateway.list", grantGateway, (*call).gatewayList),
		needsPerson(personsSetup, def("gateway.save", grantGateway, (*call).gatewaySave)),
		needsPerson(personsSignIns, def("gateway.setKey", grantGateway, (*call).gatewaySetKey)),
		needsPerson(personsSetup, def("gateway.setCerts", grantGateway, (*call).gatewaySetCerts)),
		def("gateway.test", grantGateway, (*call).gatewayTest),
		def("gateway.refresh", grantGateway, (*call).gatewayRefresh),
		def("gateway.remove", grantGateway, (*call).gatewayRemove),
		needsPerson(personsSetup, def("gateway.select", grantGateway, (*call).gatewaySelect)),
		// A provider key, and the spend cap shown with the first one, are handed over
		// as a gateway's key is, so they take its grant.
		def("key.list", grantConfigure, (*call).keyList),
		needsPerson(personsSignIns, def("key.add", grantGateway, (*call).keyAdd)),
		needsPerson(personsSignIns, def("key.scope", grantGateway, (*call).keyScope)),
		def("key.remove", grantGateway, (*call).keyRemove),
		needsPerson(personsSetup, def("budget.setDayCap", grantGateway, (*call).budgetSetDayCap)),
		// Vouching speaks for this device to another, so it's the local owner's.
		needsPerson(personsSharing, def("peer.vouch", grantConfigure, (*call).peerVouch)),
		// A link grants a paired device what it may do in a project, so it is the
		// local owner's to make or end.
		def("peer.links", grantConfigure, (*call).peerLinks),
		needsPerson(personsSharing, def("peer.linkOffer", grantConfigure, (*call).peerLinkOffer)),
		needsPerson(personsSharing, def("peer.linkAccept", grantConfigure, (*call).peerLinkAccept)),
		def("peer.linkRevoke", grantConfigure, (*call).peerLinkRevoke),
		listing(streams(def("daemon.watch", grantObserve, (*call).daemonWatch))),
		listing(def("daemon.unwatch", grantObserve, (*call).daemonUnwatch)),

		needsPerson(personsSharing, sharingChange(def("client.register", grantConfigure, (*call).clientRegister))),
		sharingChange(def("client.revoke", grantConfigure, (*call).clientRevoke)),
		needsPerson(personsSharing, sharingChange(def("session.sharing", grantConfigure, (*call).sessionSharing))),
		listing(def("session.list", grantObserve, (*call).sessionList)),
		listing(def("session.search", grantObserve, (*call).sessionSearch)),
		shared(def("session.get", grantObserve, (*call).sessionGet)),
		inSharedProject(def("session.create", grantManage, (*call).sessionCreate)),
		shared(def("session.resume", grantManage, (*call).sessionResume)),
		scopeChecked(shared(def("session.fork", grantManage, (*call).sessionFork)), (*conn).forkMay),
		shared(streams(def("session.subscribe", grantObserve, (*call).sessionSubscribe))),
		shared(def("session.read", grantObserve, (*call).sessionRead)),
		needsPerson(personsBrowser, def("session.readCapture", grantCapture, (*call).sessionReadCapture)),
		listing(def("session.unsubscribe", grantObserve, (*call).sessionUnsubscribe)),
		shared(def("session.submit", grantPrompt, (*call).sessionSubmit)),
		sharedToControl(def("session.interrupt", grantPrompt, (*call).sessionInterrupt)),
		sharedToControl(def("session.compact", grantPrompt, (*call).sessionCompact)),
		scopeChecked(sharedToControl(def("session.stop", grantPrompt, (*call).sessionStop)), (*conn).treeMay),
		scopeChecked(shared(def("session.cancel", grantManage, (*call).sessionCancel)), (*conn).treeMay),
		needsPerson(personsProject, def("session.grantFolder", grantManage, (*call).sessionGrantFolder)),
		needsPerson(personsProject, def("session.grantNetwork", grantManage, (*call).sessionGrantNetwork)),
		needsPerson(personsProject, def("session.grantGitWrite", grantManage, (*call).sessionGrantGitWrite)),
		shared(def("session.killWriter", grantManage, (*call).sessionKillWriter)),
		shared(def("session.todo", grantObserve, (*call).sessionTodo)),
		shared(def("session.checkpoints", grantObserve, (*call).sessionCheckpoints)),
		shared(def("session.revert", grantManage, (*call).sessionRevert)),
		shared(def("session.rename", grantManage, (*call).sessionRename)),
		shared(def("session.models", grantObserve, (*call).sessionModels)),
		sharedToControl(def("session.setModel", grantManage, (*call).sessionSetModel)),
		needsPerson(personsHistory, def("session.delete", grantManage, (*call).sessionDelete)),
		def("session.scrub", grantManage, (*call).sessionScrub),
		def("session.gc", grantManage, (*call).sessionsGC),
		listing(def("session.resolve", grantObserve, (*call).sessionResolve)),

		def("artifact.check", grantObserve, (*call).artifactCheck),
		def("artifact.begin", grantPrompt, (*call).artifactBegin),
		def("artifact.write", grantPrompt, (*call).artifactWrite),
		def("artifact.finish", grantPrompt, (*call).artifactFinish),
		def("artifact.discard", grantPrompt, (*call).artifactDiscard),

		def("project.list", grantObserve, (*call).projectList),
		def("project.get", grantObserve, (*call).projectGet),
		def("project.resolve", grantObserve, (*call).projectResolve),
		needsPerson(personsProject, def("project.create", grantManage, (*call).projectCreate)),
		needsPerson(personsProject, def("project.update", grantManage, (*call).projectUpdate)),
		needsPerson(personsProject, def("project.remove", grantManage, (*call).projectRemove)),
		def("project.clearBrowser", grantManage, (*call).projectClearBrowser),
		// Settings can loosen what every session in a project may do, so changing them
		// takes the grant that changes the daemon's own.
		def("project.config.get", grantObserve, (*call).projectConfigGet),
		needsPerson(personsProject, sharingChange(def("project.config.set", grantConfigure, (*call).projectConfigSet))),
		needsPerson(personsProject, sharingChange(def("project.config.unset", grantConfigure, (*call).projectConfigUnset))),
		needsPerson(personsProject, sharingChange(def("project.config.replace", grantConfigure, (*call).projectConfigReplace))),
		def("project.config.history", grantObserve, (*call).projectConfigHistory),

		anySession(shared(def("approval.list", grantApproval, (*call).approvalList))),
		shared(def("approval.decide", grantApproval, (*call).approvalDecide)),
		scopeChecked(def("approval.authenticate", grantApproval, (*call).approvalAuthenticate), (*conn).authenticateRefused),
		scopeChecked(def("approval.confirm", grantApproval, (*call).approvalConfirm), (*conn).authenticateRefused),
		scopeChecked(def("approval.challenge", grantApproval, (*call).approvalChallenge), (*conn).authenticateRefused),
		renounceApp(),
		def("remote.connect", grantRemoteConnect, (*call).remoteConnect),

		def("inbox.list", grantObserve, (*call).inboxList),
		def("escalation.list", grantObserve, (*call).escalationsList),
		def("escalation.dismiss", grantEscalationDismiss, (*call).escalationsDismiss),
		def("subscription.list", grantConfigure, (*call).subscriptionsList),
		def("channel.list", grantConfigure, (*call).channelsList),

		def("schedule.create", grantSchedule, (*call).scheduleCreate),
		def("schedule.list", grantObserve, (*call).scheduleList),
		def("schedule.update", grantSchedulePause, (*call).scheduleUpdate),
		def("schedule.delete", grantSchedule, (*call).scheduleDelete),

		// Notes are what every later session believes, so changing one is a person's, with
		// a token. Reading them and hearing of a change is not.
		def("memory.list", grantObserve, (*call).memoryList),
		def("memory.get", grantObserve, (*call).memoryGet),
		def("memory.update", grantApproval, (*call).memoryUpdate),
		def("memory.forget", grantApproval, (*call).memoryForget),
		def("memory.decide", grantApproval, (*call).memoryDecide),
		def("memory.watch", grantObserve, (*call).memoryWatch),
		def("memory.unwatch", grantObserve, (*call).memoryUnwatch),

		def("task.list", grantObserve, (*call).taskList),
		def("task.get", grantObserve, (*call).taskGet),
		def("task.cancel", grantTask, (*call).taskCancel),
		def("task.writeStdin", grantTask, (*call).taskWriteStdin),
		def("task.readOutput", grantTask, (*call).taskReadOutput),

		def("mcpAuth.list", grantMCPAuth, (*call).mcpAuthList),
		needsPerson(personsSignIns, def("mcpAuth.begin", grantMCPAuth, (*call).mcpAuthBegin)),
		needsPerson(personsSignIns, def("mcpAuth.open", grantMCPAuth, (*call).mcpAuthOpen)),
		def("mcpAuth.status", grantMCPAuth, (*call).mcpAuthStatus),
		def("mcpAuth.cancel", grantMCPAuth, (*call).mcpAuthCancel),
		needsPerson(personsSignIns, def("mcpAuth.setToken", grantMCPAuth, (*call).mcpAuthSetToken)),
		def("mcpAuth.signOut", grantMCPAuth, (*call).mcpAuthSignOut),
		def("mcpAuth.findCommand", grantMCPAuth, (*call).mcpAuthFindCommand),
		needsPerson(personsSignIns, def("mcpAuth.setEnv", grantMCPAuth, (*call).mcpAuthSetEnv)),
		def("mcpAuth.unsetEnv", grantMCPAuth, (*call).mcpAuthUnsetEnv),
	}
	all = append(all, browserMethods()...)
	all = append(all, documentMethods()...)
	all = append(all, skillRecordMethods()...)
	all = append(all, skillGenerateMethods()...)
	all = append(all, skillStoreMethods()...)
	table := make(map[string]method, len(all))
	for _, m := range all {
		checkScope(m)
		table[m.name] = m
	}
	return table
}()

// streams marks a method as one that starts a stream: see method.stream.
func streams(m method) method {
	m.stream = true
	return m
}

func hello() method {
	m := def("daemon.hello", "", (*call).daemonHello)
	m.beforeHello = true
	return m
}

// renounceApp may come before hello, as it is the first thing the app's main process
// sends on a connection it hands a page, ahead of anything the page sends.
func renounceApp() method {
	m := def("approval.renounceApp", "", (*call).approvalRenounce)
	m.beforeHello = true
	return m
}

func version() method {
	m := def("daemon.version", "", (*call).daemonVersion)
	m.beforeHello = true
	return m
}

func (c *call) daemonHello(p HelloParams) (HelloResult, error) {
	if c.c.ready {
		return HelloResult{}, fail(rpcInvalidRequest, CodeInvalidRequest, "this connection has already said hello")
	}
	if err := c.s.protocolServed(p); err != nil {
		return HelloResult{}, err
	}
	if c.c.sharingOnly && p.Credential == "" {
		return HelloResult{}, fail(rpcServerError, CodeNotPermitted, "a named client credential is required")
	}
	if p.Client.Name == "" {
		return HelloResult{}, invalidParams("client.name is required")
	}
	// The daemon's own decisions are recorded as event.DecidedByOmni. A client
	// that calls itself that, in any case or with any padding, could pass for it
	// wherever a name is shown, whatever ID it brings.
	if reservedClientName(p.Client.Name) {
		return HelloResult{}, invalidParams("client.name %q is reserved for the daemon's own decisions; choose another name", p.Client.Name)
	}
	if c.c.remote != nil {
		// A paired device's client: who it is and what it may do are this device's
		// word, from the pin, and never what it says of itself.
		c.c.identity = remoteIdentity(c.c.remote, p.Client)
		// What its pin allows, as far as anything is shared with it: a device that
		// nothing is shared with can list, and gets nothing.
		shared := c.c.currentSharingGrants()
		c.c.grants = []string{}
		for _, g := range c.c.remote.Grants {
			if slices.Contains(shared, g) {
				c.c.grants = append(c.c.grants, g)
			}
		}
	} else {
		if remoteName(p.Client.Name) {
			return HelloResult{}, invalidParams("client.name %q starts with %q, which is kept for clients on paired devices; choose another name", p.Client.Name, remoteClientPrefix)
		}
		// client: is how a named client is known everywhere: in decisions, taint and
		// idempotency keys. Nothing that says hello may take it as a name of its own.
		if sharingName(p.Client.Name) {
			return HelloResult{}, invalidParams("client.name %q starts with %q, which is kept for named clients; choose another name", p.Client.Name, sharingClientPrefix)
		}
		// Only a credential makes a named client. Without one this is the owner's
		// socket and the owner, whatever the registry says or whether it can be read.
		if p.Credential != "" {
			_, authenticated, err := c.s.cfg.SharingClients.lookup(p.Client.Name, p.Credential)
			if err != nil || !authenticated {
				return HelloResult{}, fail(rpcServerError, CodeNotPermitted, "client authentication refused")
			}
			c.s.mu.Lock()
			digest := sha256.Sum256([]byte(p.Credential))
			c.c.sharingHash = hex.EncodeToString(digest[:])
			c.c.sharingName = p.Client.Name
			c.s.mu.Unlock()
		}
		// Always both fields, so nothing in a name can pass for an ID.
		c.c.identity = clientKey(p.Client.Name, p.Client.ID)
		c.c.grants = c.s.grantsFor(p.Client)
		if c.c.sharingName != "" {
			c.c.identity = clientKey(sharingClientPrefix+c.c.sharingName, "")
			c.c.grants = c.c.currentSharingGrants()
		} else {
			c.s.mu.Lock()
			c.c.ownerName = p.Client.Name
			c.s.mu.Unlock()
		}
	}
	c.c.ready = true
	c.c.helloDue.Stop()
	return HelloResult{
		Protocol:     p.Protocol,
		Protocols:    Protocols(),
		Daemon:       DaemonInfo{Version: c.s.cfg.Version, Device: c.s.device()},
		Capabilities: c.s.capabilities(),
		Grants:       c.c.grants,
	}, nil
}

func (c *call) daemonVersion(Empty) (VersionResult, error) {
	return VersionResult{Protocol: ProtocolVersion, Protocols: Protocols(), Version: c.s.cfg.Version}, nil
}

// protocolServed refuses a client whose major this daemon doesn't serve, in words
// that say which side to update, and with data.update saying it for a program.
func (s *Server) protocolServed(p HelloParams) *Error {
	r := Protocols()
	if p.Protocol >= r.Oldest && p.Protocol <= r.Newest {
		return nil
	}
	who := "omni " + cmp.Or(s.cfg.Version, "(unknown version)")
	var err *Error
	if p.Protocol < r.Oldest {
		err = fail(rpcServerError, CodeVersionMismatch,
			"%s speaks protocol %d, and this daemon (%s) serves %s: update %s",
			clientLabel(p.Client), p.Protocol, who, r, clientLabel(p.Client))
		err.Data.Update = UpdateClient
	} else {
		err = fail(rpcServerError, CodeVersionMismatch,
			"%s speaks protocol %d, newer than this daemon (%s) serves (%s): update omni",
			clientLabel(p.Client), p.Protocol, who, r)
		err.Data.Update = UpdateDaemon
	}
	for v := r.Oldest; v <= r.Newest; v++ {
		err.Data.Supported = append(err.Data.Supported, v)
	}
	err.Data.Range = &r
	return err
}

// clientLabel names a client in a sentence.
func clientLabel(c ClientInfo) string {
	if c.Name == "" {
		return "this client"
	}
	if c.Version == "" {
		return c.Name
	}
	return c.Name + " " + c.Version
}

func (r ProtocolRange) String() string {
	if r.Oldest == r.Newest {
		return fmt.Sprintf("protocol %d", r.Newest)
	}
	return fmt.Sprintf("protocols %d to %d", r.Oldest, r.Newest)
}

func (c *call) daemonStatus(Empty) (StatusResult, error) {
	if c.s.cfg.Status != nil {
		return c.s.cfg.Status(), nil
	}
	const problem = "this daemon doesn't run native sessions"
	return StatusResult{
		Model:     ModelStatus{ReasonCode: ReasonProvider, Problem: problem},
		Providers: []ProviderStatus{},
		Sandbox:   SandboxStatus{State: SandboxUnavailable, Detail: problem},
	}, nil
}

// settings is what answers for this machine's setup, or an error if nothing does.
func (c *call) settings() (Settings, error) {
	if c.s.cfg.Settings == nil {
		return nil, notServed("this daemon keeps no settings")
	}
	return c.s.cfg.Settings, nil
}

func (c *call) daemonSettings(Empty) (SettingsResult, error) {
	s, err := c.settings()
	if err != nil {
		return SettingsResult{}, err
	}
	return s.Settings(), nil
}

func (c *call) daemonSetModel(p SetModelParams) (StatusResult, error) {
	s, err := c.settings()
	if err != nil {
		return StatusResult{}, err
	}
	// Choosing a gateway here is what gateway.select does, so it takes the same grant.
	// A backend omni.conf declares was a person's own choice to begin with.
	if g, ok := s.(GatewayNames); ok && p.Backend != "" && g.IsGateway(p.Backend) && !c.c.may(grantGateway) {
		return StatusResult{}, fail(rpcServerError, CodeNotPermitted, "choosing a gateway needs the %s grant", grantGateway)
	}
	if err := c.modelAllowed("", p.Model); err != nil {
		return StatusResult{}, err
	}
	return s.SetModel(p)
}

func (c *call) agentStatus(Empty) (AgentStatusResult, error) {
	s, err := c.settings()
	if err != nil {
		return AgentStatusResult{}, err
	}
	return s.Agents(), nil
}

func (c *call) agentLink(p AgentLinkParams) (AgentStatus, error) {
	s, err := c.settings()
	if err != nil {
		return AgentStatus{}, err
	}
	return s.LinkAgent(p)
}

func (c *call) agentCommand(p AgentCommandParams) (AgentCommandResult, error) {
	s, err := c.settings()
	if err != nil {
		return AgentCommandResult{}, err
	}
	if (p.Path == "") == (p.ProjectID == "") {
		return AgentCommandResult{}, invalidParams("agent.command takes one of path and projectId")
	}
	if p.Path != "" && !filepath.IsAbs(p.Path) {
		return AgentCommandResult{}, invalidParams("path %q is not absolute", p.Path)
	}
	return s.AgentCommand(p)
}

func (c *call) modelList(Empty) (ModelListResult, error) {
	s, err := c.settings()
	if err != nil {
		return ModelListResult{}, err
	}
	return s.Models(), nil
}

// ModelRefresher asks providers for their models. An interface because the daemon
// owns config, and imports this package.
type ModelRefresher interface {
	// RefreshModels lists one provider's models, or every one's. Gateways are left out
	// unless gateways is true, because listing one sends its key. It returns once
	// each provider has answered or run out of time, and a failure is in the result.
	RefreshModels(ctx context.Context, p ModelRefreshParams, gateways bool) (ModelListResult, error)
}

// modelRefreshWait bounds model.refresh. Each provider has a shorter time of its own,
// and they're asked together.
const modelRefreshWait = 30 * time.Second

func (c *call) modelRefresh(p ModelRefreshParams) (ModelListResult, error) {
	s, err := c.settings()
	if err != nil {
		return ModelListResult{}, err
	}
	r, ok := s.(ModelRefresher)
	if !ok {
		return ModelListResult{}, notServed("this daemon doesn't list providers' models")
	}
	// Listing a gateway sends its key, which is gateway.test's to do, so it takes that
	// grant. Without it, a refresh of every provider leaves gateways as they are.
	gateways := c.c.may(grantGateway)
	if g, ok := s.(GatewayNames); ok && p.Provider != "" && g.IsGateway(p.Provider) && !gateways {
		return ModelListResult{}, fail(rpcServerError, CodeNotPermitted, "listing a gateway's models needs the %s grant", grantGateway)
	}
	ctx, stop := context.WithTimeout(c.ctx, modelRefreshWait)
	defer stop()
	return r.RefreshModels(ctx, p, gateways)
}

// look returns what a session adds up to now, from its writer if it has one here
// or down a socket, and otherwise from its summary, which doesn't disturb a session
// that nothing is writing.
func (c *call) look(sum *summary, stuck bool) (*fold, bool) {
	if l := c.line(sum.meta); l != nil {
		defer c.s.hub.done(l)
		return l.w.view(), c.s.aliveGiven(sum.meta, l.w, stuck)
	}
	alive := c.s.aliveGiven(sum.meta, nil, stuck)
	if alive || !sum.fold.running {
		return sum.fold, alive
	}
	f := sum.fold.view()
	f.abandon()
	return f, false
}

// alive says whether anything is writing a session, for a client to be told, given
// its writer if it has one here. Having it open here says nothing about a wrapped
// session, which this daemon only ever has open for a moment: what counts is whether
// its launch process exists, and looking at the session can't change that.
func (s *Server) alive(meta event.SessionMeta, w sessionWriter) bool {
	return s.aliveGiven(meta, w, s.hub.stuck(meta.ID))
}

// aliveGiven is alive for a caller that shows stuck as well. A session's state and its
// StuckWriter have to come from the one reading, as the sweep can move between two, and
// a client would see a stuck writer on a session that reads as fine.
func (s *Server) aliveGiven(meta event.SessionMeta, w sessionWriter, stuck bool) bool {
	if stuck {
		return false
	}
	if meta.Kind == nativeKind || meta.Kind == "skillrun" {
		return w != nil
	}
	if _, ok := w.(*remote); ok {
		return true
	}
	return sessionlog.Writing(meta)
}

// line returns the session if there is a way to it, with a use the caller must
// end. A wrapped session the daemon hasn't met yet is reached here, so the sweep
// is never what a client is waiting for.
func (c *call) line(meta event.SessionMeta) *live {
	if l := c.s.hub.held(meta.ID); l != nil {
		return l
	}
	if meta.Kind == nativeKind {
		return nil
	}
	return c.s.hub.tap(c.ctx, meta.ID)
}

// history returns a session's entries, through the writer if another process has
// the session. A one-off look at the files of a session nothing is writing is fine.
func (c *call) history(meta event.SessionMeta) ([]event.Entry, error) {
	if l := c.line(meta); l != nil {
		defer c.s.hub.done(l)
		if r, ok := l.w.(*remote); ok {
			return r.entries(c.ctx)
		}
	}
	return c.s.cfg.Sessions.Peek(c.ctx, meta.ID, 0)
}

// historyFrom calls fn on a session's entries from seq from, oldest first, through the
// writer if another process has the session. It streams, so it holds one entry of a
// log of any size.
func (c *call) historyFrom(meta event.SessionMeta, from uint64, fn func(event.Entry) error) error {
	if l := c.line(meta); l != nil {
		defer c.s.hub.done(l)
		if r, ok := l.w.(*remote); ok {
			return r.each(c.ctx, from, fn)
		}
	}
	return c.s.cfg.Sessions.Walk(c.ctx, meta.ID, from, func(l sessionlog.Line) error {
		e, err := l.Entry()
		if err != nil {
			return fmt.Errorf("%w: seq %d: %v", sessionlog.ErrCorrupt, l.Seq, err)
		}
		return fn(e)
	})
}

func (c *call) sessionOf(sum *summary) Session {
	stuck := c.s.hub.stuck(sum.meta.ID)
	f, live := c.look(sum, stuck)
	s := c.s.named(f.session(sum.meta, live, dayOf(c.s.now())))
	if stuck {
		s.StuckWriter = &StuckWriter{PID: holderPID(sum.meta)}
	} else if why := c.s.hub.unverifiedWhy(sum.meta.ID); why != "" {
		s.UnverifiedWriter = &UnverifiedWriter{Reason: why}
	}
	return c.c.shownSession(s)
}

func (c *call) sessionByID(id event.SessionID) (Session, error) {
	sum, err := c.s.sums.latest(c.ctx, id)
	if err != nil {
		return Session{}, err
	}
	return c.sessionOf(sum), nil
}

func (c *call) sessionList(p ListSessionsParams) (ListSessionsResult, error) {
	sums, err := c.s.sums.all(c.ctx)
	if err != nil {
		return ListSessionsResult{}, err
	}
	// A parent this client can't see is one it can't ask about either: its children
	// are hidden with it, and the answer is the same as for no such session.
	if p.Parent != "" && !c.c.sessionMay(p.Parent, grantObserve) {
		return ListSessionsResult{Sessions: []Session{}}, nil
	}
	sums = slices.DeleteFunc(slices.Clone(sums), func(sum *summary) bool { return !c.c.sessionMay(sum.meta.ID, grantObserve) })
	if p.Cursor != "" {
		i, ok := cursorPosition(sums, p.Cursor)
		if !ok {
			return ListSessionsResult{}, invalidParams("unknown cursor %q", p.Cursor)
		}
		sums = sums[i:]
	}
	limit := p.Limit
	if limit <= 0 {
		limit = defaultSessionPage
	}
	limit = min(limit, maxSessionPage)

	out := ListSessionsResult{Sessions: []Session{}}
	notedProjects := map[event.ProjectID]bool{}
	var lastMs int64 // when the last session on the page was created
	for _, sum := range sums {
		m := sum.meta
		if p.ProjectID != "" && m.ProjectID != p.ProjectID {
			continue
		}
		if p.Parent != "" && (m.Parent == nil || m.Parent.Session != p.Parent) {
			continue
		}
		s := c.sessionOf(sum)
		if p.State != "" && s.State != p.State {
			continue
		}
		if len(out.Sessions) == limit {
			out.NextCursor = sessionCursor(out.Sessions[limit-1].ID, lastMs)
			break
		}
		out.Sessions = append(out.Sessions, s)
		lastMs = m.CreatedAtMs
		if !c.c.scoped() {
			out.SharingNotes = append(out.SharingNotes, c.s.listNotes(sum, notedProjects)...)
		}
	}
	return out, nil
}

// sessionCursor is a page's end as a place in the listing's order, which is by
// creation and then ID, so the session it names can be deleted before the next page
// is asked for and the listing still resumes after where it was.
func sessionCursor(id event.SessionID, createdMs int64) string {
	return strconv.FormatInt(createdMs, 10) + ":" + string(id)
}

// cursorPosition is the index of the first session after the cursor's place. A bare
// ID, which earlier daemons gave out, is found by ID if that session is still there.
func cursorPosition(sums []*summary, cursor string) (int, bool) {
	if ms, id, ok := strings.Cut(cursor, ":"); ok {
		created, err := strconv.ParseInt(ms, 10, 64)
		if err != nil || id == "" {
			return 0, false
		}
		i := slices.IndexFunc(sums, func(s *summary) bool {
			return s.meta.CreatedAtMs > created || s.meta.CreatedAtMs == created && string(s.meta.ID) > id
		})
		if i < 0 {
			i = len(sums)
		}
		return i, true
	}
	i := slices.IndexFunc(sums, func(s *summary) bool { return string(s.meta.ID) == cursor })
	return i + 1, i >= 0
}

// listNotes are the sharing notes a listed session adds: its project's, once per
// project (noted), and its own list's.
func (s *Server) listNotes(sum *summary, noted map[event.ProjectID]bool) []SharingNote {
	var out []SharingNote
	if id := sum.meta.ProjectID; id != "" && !noted[id] {
		noted[id] = true
		if s.cfg.Projects != nil {
			if pr, err := s.cfg.Projects.GetProject(id); err == nil {
				if ps, err := config.ParseProjectSettings(pr.Settings); err == nil {
					for _, n := range s.sharingNotes(ps.Sharing()) {
						n.ProjectID = id
						out = append(out, n)
					}
				}
			}
		}
	}
	if sum.fold.sharing != nil {
		for _, n := range s.sharingNotes(sum.fold.sharing.Entries) {
			n.SessionID = sum.meta.ID
			out = append(out, n)
		}
	}
	return out
}

func (c *call) sessionGet(p SessionRef) (SessionResult, error) {
	s, err := c.sessionByID(p.SessionID)
	return SessionResult{s}, err
}

func checkInput(in Input) error {
	if len(in.Content) == 0 {
		return invalidParams("input has no content")
	}
	seen := map[event.ArtifactID]bool{}
	for _, part := range in.Content {
		switch part.Type {
		case event.PartText:
			if part.Text == "" {
				return invalidParams("input has an empty text part")
			}
			// Only the daemon writes these: what one says decides what a sandbox opens.
			if part.Artifact != nil {
				return invalidParams("a text part can't name an artifact")
			}
		case event.PartArtifact:
			if err := checkReference(part, seen); err != nil {
				return err
			}
		default:
			// A request only carries text, so anything else would be accepted here and
			// then silently never reach the model.
			return invalidParams("input part has type %q: only text and artifact are supported", part.Type)
		}
	}
	// What counts is the size it goes out at, which can be three times what came
	// in, because it has to fit in a frame every time a client replays the log.
	data, err := event.Marshal(in.Content)
	if err != nil {
		return err
	}
	if len(data) > maxInput {
		return invalidParams("input is %d bytes encoded, over the %d that fit in a frame", len(data), maxInput)
	}
	return nil
}

func userMessage(id event.ItemID, in Input) event.Item {
	return event.Item{ID: id, Body: event.UserMessage{Content: in.Content, Source: event.SourceHuman}}
}

// inputMode reads a submit's mode. Steer is what a message without one does, so it
// is never written, and the log of a steered message is what it always was.
func inputMode(mode event.InputMode) (event.InputMode, error) {
	switch mode {
	case "", event.ModeSteer:
		return "", nil
	case event.ModeNow:
		return mode, nil
	}
	return "", invalidParams("mode is %q: it is steer or now", mode)
}

// sessionCreate takes the new session's ID from the key, so a retry lands on the
// first attempt, even if that attempt died before it could add the input. The
// session keeps a fingerprint of what made it, so that the same key asking for
// anything else is refused, which the input's own item can't do for a first attempt
// that died before adding it.
func (c *call) sessionCreate(p CreateSessionParams) (SessionResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return SessionResult{}, err
	}
	if p.ProjectID == "" && p.Path == "" {
		return SessionResult{}, invalidParams("projectId or path is required")
	}
	if p.Path != "" && !filepath.IsAbs(p.Path) {
		return SessionResult{}, invalidParams("path %q is not absolute", p.Path)
	}
	// A path finds or makes the project a session starts in, and its folders, as
	// project.create does. Starting one in a project that is there already doesn't.
	if p.Path != "" {
		if err := c.c.personFor(c.ctx, "session.create with a path", personsProject); err != nil {
			return SessionResult{}, err
		}
	}
	if p.Input != nil {
		if err := checkInput(*p.Input); err != nil {
			return SessionResult{}, err
		}
	}
	if p.Agent != "" && p.Agent != string(nativeKind) {
		return c.createWrapped(key, p)
	}
	p.Agent = "" // so "native" and nothing are the same request

	id := sessionIDFor(key)
	l, err := c.startOrFind(id, p)
	if err != nil {
		return SessionResult{}, err
	}
	defer c.s.hub.done(l)
	if err := c.s.prepare(c.ctx, l); err != nil {
		return SessionResult{}, err
	}
	if p.Input != nil {
		in, err := c.attach(l, id, key, *p.Input, guardNone)
		if err != nil {
			return SessionResult{}, err
		}
		item, err := c.sharedInput(l, itemIDFor(key), in)
		if err != nil {
			return SessionResult{}, err
		}
		if _, err := l.w.once(c.ctx, item, guardNone); err != nil {
			return SessionResult{}, err
		}
		c.s.drive(l)
	}
	s, err := c.sessionByID(id)
	return SessionResult{s}, err
}

// createWrapped starts Claude Code or Codex for a client, with no terminal. Its
// launch process is the session's writer, and this waits until it can be
// reached, and then gives it the input as session.submit would. The key makes the
// ID, as for a native session, and a retry finds the session the first attempt
// started rather than start another.
func (c *call) createWrapped(key string, p CreateSessionParams) (SessionResult, error) {
	if c.s.cfg.Wrapped == nil {
		return SessionResult{}, unavailable(CapWrapped)
	}
	if p.Model != "" {
		return SessionResult{}, invalidParams("%s picks its own model, so session.create can't name one with it", p.Agent)
	}
	if p.ProjectID != "" && p.Path != "" {
		return SessionResult{}, invalidParams("a session with an agent takes one of projectId and path")
	}
	id := sessionIDFor(key)
	q := p
	q.ClientMsgID = ""
	request, err := fingerprint(q)
	if err != nil {
		return SessionResult{}, err
	}
	l, err := c.startWrapped(id, request, p)
	if err != nil {
		return SessionResult{}, err
	}
	defer c.s.hub.done(l)
	if p.Input != nil {
		in, err := c.attach(l, id, key, *p.Input, guardNone)
		if err != nil {
			return SessionResult{}, err
		}
		item, err := c.sharedInput(l, itemIDFor(key), in)
		if err != nil {
			return SessionResult{}, err
		}
		if _, err := l.w.once(c.ctx, item, guardNone); err != nil {
			return SessionResult{}, err
		}
	}
	s, err := c.sessionByID(id)
	return SessionResult{s}, err
}

// startWrapped finds the session a key started, or starts it. Starts are one at a
// time, as they take an agent's start-up, which is too long to keep native sessions
// waiting under createMu.
func (c *call) startWrapped(id event.SessionID, request string, p CreateSessionParams) (*live, error) {
	c.s.wrappedMu.Lock()
	defer c.s.wrappedMu.Unlock()
	if l, err := c.find(id, request); l != nil || err != nil {
		return l, err
	}
	if err := c.s.checkName(id, p.Name); err != nil {
		return nil, err
	}
	start := WrappedStart{Session: id, Request: request, Agent: p.Agent, ProjectID: p.ProjectID, Path: p.Path}
	if err := c.s.cfg.Wrapped.Start(c.ctx, start); err != nil {
		return nil, err
	}
	l, err := c.s.hub.use(c.ctx, id)
	if err != nil {
		return nil, err
	}
	if c.s.cfg.Names != nil && p.Name != "" {
		if err := c.s.cfg.Names.Name(id, p.Name); err != nil {
			c.s.logf("api: name %s: %v", id, err)
		}
	}
	return l, nil
}

func (c *call) startOrFind(id event.SessionID, p CreateSessionParams) (*live, error) {
	p.ClientMsgID = ""
	request, err := fingerprint(p)
	if err != nil {
		return nil, err
	}
	if l, err := c.find(id, request); l != nil || err != nil {
		return l, err
	}
	// The plan reads the repo, which is the repo's to make slow. It can run twice
	// for a retry overlapping the first attempt; only one gets to start.
	meta := event.SessionMeta{ID: id, Kind: nativeKind, ProjectID: p.ProjectID, Model: p.Model, Name: p.Name, Request: request}
	meta, ignored, err := c.s.cfg.Projects.PlanSession(meta, p.Path)
	if err != nil {
		return nil, err
	}
	if err := c.modelAllowed(meta.ProjectID, meta.Model); err != nil {
		return nil, err
	}
	c.s.sandboxMode(&meta)

	c.s.createMu.Lock()
	defer c.s.createMu.Unlock()
	if l, err := c.findLocked(id, request, ""); l != nil || err != nil {
		return l, err
	}
	if err := c.s.checkName(id, p.Name); err != nil {
		return nil, err
	}
	log, lease, err := c.s.cfg.Projects.StartSession(c.ctx, meta, ignored)
	if err != nil {
		return nil, err
	}
	c.s.startedExternal(meta)
	l, err := c.s.hub.adopt(c.ctx, id, log, lease)
	if err != nil {
		return nil, err
	}
	// After the session exists, so that a crash here costs a name that didn't take
	// and never a name kept for a session that isn't there. createMu covers the two
	// steps, and the check above means only the disk can refuse this.
	if c.s.cfg.Names != nil && p.Name != "" {
		if err := c.s.cfg.Names.Name(id, p.Name); err != nil {
			c.s.logf("api: name %s: %v", id, err)
		}
	}
	return l, nil
}

// find returns the session if it exists, or nil if it doesn't.
func (c *call) find(id event.SessionID, request string) (*live, error) {
	c.s.createMu.Lock()
	defer c.s.createMu.Unlock()
	return c.findLocked(id, request, "")
}

// findLocked returns the session a key already made, if that is what this request
// would have made. Anything else there means the key was used for something else,
// and writing to that session would mix up two sessions for good. forkOf is empty
// for a session that isn't a fork.
func (c *call) findLocked(id event.SessionID, request string, forkOf event.SessionID) (*live, error) {
	meta, err := c.s.cfg.Sessions.Get(c.ctx, id)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if meta.Request != request || meta.ForkOf != forkOf {
		return nil, errKeyReused
	}
	return c.s.hub.use(c.ctx, id)
}

func noticeItem(id event.ItemID, code, text string) event.Item {
	return event.Item{ID: id, Body: event.Notice{Level: "info", Code: code, Text: text}}
}

func (c *call) sessionResume(p ResumeParams) (SessionResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return SessionResult{}, err
	}
	if meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID); err == nil && meta.Wake != nil {
		return SessionResult{}, fail(rpcServerError, CodeNotPermitted, "a session that answers a peer runs only when the daemon starts it")
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return SessionResult{}, err
	}
	defer c.s.hub.done(l)
	if l.w.view().ended {
		item := noticeItem(itemIDFor(key), noticeResumed, "session resumed")
		if _, err := l.w.once(c.ctx, item, guardNone); err != nil {
			return SessionResult{}, err
		}
	}
	if p.Retry {
		if err := c.retry(l, key); err != nil {
			return SessionResult{}, err
		}
	}
	if c.s.canCarryOn(l) {
		c.s.drive(l)
	}
	s, err := c.sessionByID(p.SessionID)
	return SessionResult{s}, err
}

// retry asks for a failed turn again. A session's own commands don't get to: the turn
// costs money, and whether to spend it again is the person's to say. A turn that left
// work waiting, a run that couldn't start, needs no mark: resume carries on with it.
func (c *call) retry(l *live, key string) error {
	if !c.c.scoped() {
		if err := c.outsideSessions(); err != nil {
			return fail(rpcServerError, CodeNotPermitted, "%s, so it can't run a turn again", err)
		}
	}
	entries, err := c.s.cfg.Sessions.Peek(c.ctx, l.id, 0)
	if err != nil {
		return err
	}
	if loop.CanRetry(entries) {
		_, err = l.w.once(c.ctx, noticeItem(itemIDFor(key), loop.NoticeTurnRetried, "trying again"), guardOpen)
		return err
	}
	if !c.s.canCarryOn(l) {
		return fail(rpcServerError, CodeNotPermitted, "there is nothing to try again")
	}
	return nil
}

// sessionFork copies the log to a new session whose ID comes from the key. It
// doesn't go through PlanSession because a fork's project and folders are the
// source's, not whatever the project says now. Item IDs and seqs stay as they
// were. Request bodies stay with the source, so a copied model call's bodyRef only
// means something in the session the notice names. A fork from before a grant goes
// without it, but going back in a conversation gives back no access the source has
// since lost, so what was taken away is granted at the end of the copy, where the
// model hears of it.
func (c *call) sessionFork(p ForkParams) (ForkResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return ForkResult{}, err
	}
	source, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return ForkResult{}, err
	}
	if source.Wake != nil {
		return ForkResult{}, fail(rpcServerError, CodeNotPermitted, "a session that answers a peer can't be forked")
	}
	// The source is read twice, a stream each time, and never held: once for what the
	// fork is given, and again to copy it. It is copied as far as the first read got,
	// whatever it has gone on to since.
	var last uint64
	var grants []event.Entry
	var used *int64            // the context the copy's latest usage says it took
	var family string          // the API style the copied history is in
	var network, gitWrite bool // what the copy's own grants leave on
	var switched string        // the model a person chose for the source as of the copy
	err = c.historyFrom(source, 0, func(e event.Entry) error {
		last = e.Seq
		switch b := e.Item.Body.(type) {
		case event.FolderGrant:
			grants = append(grants, e)
		case event.ContextPrefix:
			if p.FromSeq == nil || e.Seq <= *p.FromSeq {
				family = b.Family
			}
		case event.NetworkGrant:
			if p.FromSeq == nil || e.Seq <= *p.FromSeq {
				network = b.Allow
			}
		case event.GitWriteGrant:
			if p.FromSeq == nil || e.Seq <= *p.FromSeq {
				gitWrite = b.Allow
			}
		case event.Notice:
			if p.FromSeq == nil || e.Seq <= *p.FromSeq {
				switched = loop.SwitchedBy(switched, b)
			}
		case event.Usage:
			if p.FromSeq == nil || e.Seq <= *p.FromSeq {
				if b.Context != nil && b.Context.Used != nil {
					used = b.Context.Used
				}
			}
		}
		return nil
	})
	if err != nil {
		return ForkResult{}, err
	}
	if p.Model != "" && family != "" && c.s.cfg.APIStyle != nil {
		// The history is in its API's own shape and isn't translated. Said here, a fork
		// that can't run costs nothing, and it isn't first found out by its first run.
		if style, ok := c.s.cfg.APIStyle(source.ProjectID, p.Model); ok && style != family {
			return ForkResult{}, invalidParams("%v", loop.StyleChange(p.SessionID, family, style))
		}
	}
	if switched != "" {
		// A fork goes on with what its source ran on where it was copied, and the
		// switch it copies is the source's: the fork's notice ends it.
		source.Model = switched
	}
	forkModel := p.Model
	if forkModel == "" {
		forkModel = source.Model
	}
	if err := c.modelAllowed(source.ProjectID, forkModel); err != nil {
		return ForkResult{}, err
	}
	source.Inherited = project.Inherit(source, grants)
	now := project.WithGrants(source.Folders, grants)
	through := last
	if p.FromSeq != nil {
		if *p.FromSeq > last {
			return ForkResult{}, invalidParams("fromSeq %d is past the end of the log", *p.FromSeq)
		}
		through = *p.FromSeq
	}
	before := slices.DeleteFunc(slices.Clone(grants), func(e event.Entry) bool { return e.Seq > through })
	var taken []event.Item
	if p.Path != "" {
		// A fork that works somewhere else keeps none of its source's write access, and
		// what the copied history granted is taken back before the fork's first turn.
		if err := c.checkForkPath(source, p.Path); err != nil {
			return ForkResult{}, err
		}
		for i, g := range scratchTaken(before, p.Path, network, gitWrite) {
			taken = append(taken, event.Item{ID: itemIDFor(fmt.Sprintf("%s\x00taken\x00%d", key, i)), Body: g})
		}
	} else {
		for i, g := range project.Taken(project.WithGrants(source.Folders, before), now) {
			taken = append(taken, event.Item{ID: itemIDFor(fmt.Sprintf("%s\x00taken\x00%d", key, i)), Body: g})
		}
	}

	// A source with a sharing list of its own gives the copy none: the copy is hidden
	// whatever point it is taken from, as a list set after that point still speaks
	// for what the source holds. The owner shares the copy on purpose, or not at all.
	if sum, err := c.s.sums.latest(c.ctx, p.SessionID); err != nil {
		return ForkResult{}, err
	} else if sum.fold.sharing != nil {
		taken = append(taken, event.Item{ID: itemIDFor(key + "\x00sharing"), Body: event.Sharing{Action: "override", By: c.c.identity}})
	}

	id := sessionIDFor(key)
	l, err := c.forkTarget(id, source, p)
	if err != nil {
		return ForkResult{}, err
	}
	defer c.s.hub.done(l)
	// A fork is native, so nothing but this daemon writes it.
	w, err := localWriter(c.ctx, l.w)
	if err != nil {
		return ForkResult{}, err
	}

	text := fmt.Sprintf("forked from %s at seq %d", p.SessionID, through)
	read := func(from uint64, fn func(event.Entry) error) error { return c.historyFrom(source, from, fn) }
	if err := w.copyFrom(c.ctx, through, read, taken, noticeItem(itemIDFor(key), noticeForked, text)); err != nil {
		return ForkResult{}, err
	}
	s, err := c.sessionByID(id)
	if err != nil {
		return ForkResult{}, err
	}
	return ForkResult{Session: s, Rebuild: RebuildEstimate{ContextTokens: used}}, nil
}

func (c *call) forkTarget(id event.SessionID, source event.SessionMeta, p ForkParams) (*live, error) {
	p.ClientMsgID = ""
	request, err := fingerprint(p)
	if err != nil {
		return nil, err
	}
	c.s.createMu.Lock()
	defer c.s.createMu.Unlock()
	if l, err := c.findLocked(id, request, source.ID); l != nil || err != nil {
		return l, err
	}
	model := p.Model
	if model == "" {
		model = source.Model
	}
	if err := c.s.checkName(id, ""); err != nil {
		return nil, err
	}
	meta := event.SessionMeta{
		ID:        id,
		Kind:      nativeKind,
		ProjectID: source.ProjectID,
		Folders:   source.Folders,
		Inherited: source.Inherited,
		Name:      source.Name,
		Model:     model,
		ForkOf:    source.ID,
		Request:   request,
		Role:      source.Role, // a fork of a browser session is one
	}
	if p.Path != "" {
		// Its folders are the one it was given, as a session started there would have
		// them, and nothing the source could write comes with it.
		meta.ProjectID, meta.Folders, meta.Inherited = "", nil, nil
		if meta, _, err = c.s.cfg.Projects.PlanSession(meta, p.Path); err != nil {
			return nil, err
		}
		meta.Model = model
	}
	c.s.sandboxMode(&meta)
	log, lease, err := c.s.cfg.Sessions.Create(c.ctx, meta)
	if err != nil {
		return nil, err
	}
	c.s.startedExternal(meta)
	return c.s.hub.adopt(c.ctx, id, log, lease)
}

// checkForkPath refuses a folder for a fork to work in that is the source's own, or
// inside or around it: the point of one is to leave the source's files alone.
func (c *call) checkForkPath(source event.SessionMeta, path string) error {
	if !filepath.IsAbs(path) {
		return invalidParams("path %q is not absolute", path)
	}
	path = filepath.Clean(path)
	inside := func(dir, p string) bool {
		rel, err := filepath.Rel(dir, p)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	for _, f := range slices.Concat(source.Folders, source.Inherited) {
		if inside(f.Path, path) || inside(path, f.Path) {
			return invalidParams("path %q overlaps %q, which the source session works in: a fork given a path must not share files with its source", path, f.Path)
		}
	}
	return nil
}

// scratchTaken is what a fork working in its own folder at path takes back of what the
// history it copied had granted: write access to anywhere else becomes read-only, and
// network and git settings that were left on go off.
func scratchTaken(grants []event.Entry, path string, network, gitWrite bool) []event.Body {
	var out []event.Body
	seen := map[string]bool{}
	for _, e := range grants {
		if g, ok := e.Item.Body.(event.FolderGrant); ok && g.Access == event.AccessRW && !seen[g.Path] && g.Path != path {
			seen[g.Path] = true
			out = append(out, event.FolderGrant{Path: g.Path, Access: event.AccessRO})
		}
	}
	if network {
		out = append(out, event.NetworkGrant{Allow: false})
	}
	if gitWrite {
		out = append(out, event.GitWriteGrant{Allow: false})
	}
	return out
}

func (c *call) sessionSubscribe(p SubscribeParams) (SubscribeResult, error) {
	if err := c.c.roomToFollow(); err != nil {
		return SubscribeResult{}, err
	}

	ctx, cancel := context.WithCancel(c.c.ctx)
	sub := &subscription{
		id:        c.c.newSubID(),
		s:         c.s,
		c:         c.c,
		ctx:       ctx,
		cancel:    cancel,
		tree:      p.Tree,
		deltas:    p.Deltas,
		fromGiven: p.From != nil,
		cursors:   p.Cursors,
		claimed:   map[event.SessionID]bool{},
		nodes:     map[event.SessionID]*node{},
	}
	var states []SessionState
	root, err := sub.add(p.SessionID, p.From, &states, false)
	if err != nil {
		sub.stop()
		return SubscribeResult{}, err
	}
	c.c.addSub(sub)
	sub.start(root)
	c.after = append(c.after, sub.arm)
	for i := range states {
		states[i].PendingApprovals = c.c.shownApprovals(states[i].PendingApprovals)
	}
	return SubscribeResult{SubscriptionID: sub.id, SessionState: states[0], Tree: states[1:]}, nil
}

const (
	readDefault = 500     // entries, if the client doesn't say
	readMax     = 2000    // entries in one answer
	readBudget  = 4 << 20 // bytes of entries in one answer, so one frame stays well inside maxFrame
)

var errReadFull = errors.New("api: read full")

// sessionRead returns a stretch of the log from its files, so a client can read
// back past where its subscription began without following the session from there.
// It never takes a session's lease, as a snapshot of a wrapped session doesn't.
func (c *call) sessionRead(p ReadParams) (ReadResult, error) {
	if _, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID); err != nil {
		return ReadResult{}, err
	}
	limit := p.Limit
	switch {
	case limit < 0:
		return ReadResult{}, fail(rpcInvalidParams, CodeInvalidParams, "limit %d is negative", limit)
	case limit == 0:
		limit = readDefault
	}
	limit = min(limit, readMax)
	out := ReadResult{Entries: []event.Entry{}, Next: p.From}
	size := 0
	err := c.s.cfg.Sessions.Walk(c.ctx, p.SessionID, p.From, func(l sessionlog.Line) error {
		if len(out.Entries) == limit {
			return errReadFull
		}
		e, err := l.Entry()
		if err != nil {
			return fmt.Errorf("%w: seq %d: %v", sessionlog.ErrCorrupt, l.Seq, err)
		}
		e = c.c.shown(e)
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if len(data) > readBudget {
			// As a subscription does, so a reader meets the same notice.
			text := fmt.Sprintf("entry %d is too big to send", e.Seq)
			e.Item = event.Item{ID: e.Item.ID, Body: event.Notice{Level: "warn", Code: NoticeEntryTooBig, Text: text}}
			data = nil
		}
		if size > 0 && size+len(data) > readBudget {
			return errReadFull
		}
		size += len(data)
		out.Entries = append(out.Entries, e)
		out.Next = e.Seq + 1
		return nil
	})
	if err != nil && !errors.Is(err, errReadFull) {
		return ReadResult{}, err
	}
	return out, nil
}

func (c *call) sessionUnsubscribe(p UnsubscribeParams) (Empty, error) {
	sub := c.c.takeSub(p.SubscriptionID)
	if sub == nil {
		return Empty{}, fail(rpcServerError, CodeNotFound, "no subscription %q", p.SubscriptionID)
	}
	sub.stop()
	return Empty{}, nil
}

func (c *call) sessionSubmit(p SubmitParams) (SubmitResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return SubmitResult{}, err
	}
	if err := checkInput(p.Input); err != nil {
		return SubmitResult{}, err
	}
	mode, err := inputMode(p.Mode)
	if err != nil {
		return SubmitResult{}, err
	}
	// A message now interrupts the turn, which is control's. Only the person, on a
	// device marked theirs and allowed control, may do that from elsewhere.
	if c.c.scoped() && mode == event.ModeNow && !(c.c.ownDevice() && slices.Contains(c.c.remote.Grants, grantManage) && c.c.sharingLevel(p.SessionID) == "control") {
		return SubmitResult{}, fail(rpcServerError, CodeNotPermitted, "shared messages cannot interrupt a turn")
	}
	// The loop takes a message now as the person speaking, and it lifts a no and a
	// stop the person gave in the turn, live and when the turn is taken up again (see
	// cutInNow in the loop's now.go, and heardFold in its view.go). Giving a
	// stop is the person's own client's (mayStop), so lifting one is too: a command a
	// session started can't undo the person's stop with "now".
	if !c.c.scoped() && mode == event.ModeNow {
		if err := c.outsideSessions(); err != nil {
			return SubmitResult{}, fail(rpcServerError, CodeNotPermitted, "%s, so it can't send a message now; send it without --now", err)
		}
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return SubmitResult{}, err
	}
	// Only omni's own loop knows how to cut a response off. A wrapped agent would
	// take the message as steered, which isn't what was asked.
	if mode == event.ModeNow && meta.Kind != nativeKind {
		return SubmitResult{}, fail(rpcServerError, CodeNotNative, "only omni's own sessions can take a message now; send it without --now")
	}
	if why := inputRefused(meta, c.s.alive(meta, nil)); why != "" {
		return SubmitResult{}, fail(rpcServerError, CodeNotNative, "%s", why)
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return SubmitResult{}, err
	}
	defer c.s.hub.done(l)
	in, err := c.attach(l, p.SessionID, key, p.Input, guardOpen)
	if err != nil {
		return SubmitResult{}, err
	}
	item, err := c.sharedInput(l, itemIDFor(key), in)
	if err != nil {
		return SubmitResult{}, err
	}
	msg := item.Body.(event.UserMessage)
	msg.Mode = mode
	item.Body = msg
	seq, err := l.w.once(c.ctx, item, guardOpen)
	if err != nil {
		return SubmitResult{}, err
	}
	c.s.drive(l)
	return SubmitResult{Accepted: true, Seq: seq}, nil
}

// sessionInterrupt puts the request in the log, where whatever runs the session
// finds it. It has no clientMsgId in the common case: interrupting twice is
// harmless, but one given is honoured.
func (c *call) sessionInterrupt(p InterruptParams) (Empty, error) {
	var id event.ItemID
	if p.ClientMsgID != "" {
		key, err := c.key(p.ClientMsgID)
		if err != nil {
			return Empty{}, err
		}
		id = itemIDFor(key)
	} else {
		var err error
		if id, err = randomItemID(); err != nil {
			return Empty{}, err
		}
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return Empty{}, err
	}
	if why := stopRefused(meta, c.s.alive(meta, nil)); meta.Kind != nativeKind && why != "" {
		return Empty{}, fail(rpcServerError, CodeNotNative, "%s", why)
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return Empty{}, err
	}
	defer c.s.hub.done(l)
	text := "interrupt requested"
	if p.TurnID != "" {
		text += " for turn " + string(p.TurnID)
	}
	item := noticeItem(id, noticeInterrupt, text)
	item.TurnID = p.TurnID
	_, err = l.w.once(c.ctx, item, guardNone)
	return Empty{}, err
}

// sessionCompact puts the request in the log and waits for the session's runner to
// answer it there, which on a busy session is at its next step. The grant is prompt
// and not observe because this spends, and changes what the model is sent next. A
// run goes on to whatever else a log has waiting, so one isn't started just for this
// on a session where that would start a turn nobody asked for. The session is held
// until the answer, and it can take a while, so the connection isn't: see call.later.
func (c *call) sessionCompact(p CompactParams) (CompactResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return CompactResult{}, err
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return CompactResult{}, err
	}
	if meta.Kind != nativeKind {
		return CompactResult{}, fail(rpcServerError, CodeNotNative, "Claude Code and Codex compact for themselves: omni can't do it for a wrapped session")
	}
	if c.s.cfg.Native == nil {
		return CompactResult{}, unavailable(CapNative)
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return CompactResult{}, err
	}
	if err := c.c.roomToWait(); err != nil {
		c.s.hub.done(l)
		return CompactResult{}, err
	}
	release := func() {
		c.c.doneWaiting()
		c.s.hub.done(l)
	}
	w, seq, answered, err := c.askToCompact(l, itemIDFor(key))
	if err != nil {
		release()
		return CompactResult{}, err
	}
	if !answered {
		c.s.drive(l)
	}
	c.later = func() (any, error) {
		defer release()
		return compactionResult(c.ctx, w, seq)
	}
	return CompactResult{}, nil
}

// askToCompact logs a request, or finds the one a retry is for, and says whether it
// has been answered already. Only a new request can be refused.
func (c *call) askToCompact(l *live, id event.ItemID) (*writer, uint64, bool, error) {
	w, err := localWriter(c.ctx, l.w)
	if err != nil {
		return nil, 0, false, err
	}
	if !w.has(id) && !c.s.runningNow(l.id) {
		if w.wouldTurn() {
			return nil, 0, false, fail(rpcServerError, CodeSessionBusy, "the session has work waiting: session.resume carries it on, and it can compact after that")
		}
	}
	seq, err := w.once(c.ctx, noticeItem(id, noticeCompact, "compaction requested"), guardOpen)
	if err != nil {
		return nil, 0, false, err
	}
	since, err := w.Read(c.ctx, seq+1, 0)
	if err != nil {
		return nil, 0, false, err
	}
	answered := slices.ContainsFunc(since, func(e event.Entry) bool {
		_, ok := loop.AnswerToCompaction(e)
		return ok
	})
	return w, seq, answered, nil
}

// compactionResult follows the log past a request until something answers it. Every
// way a run can end leaves an answer, so this ends with that or with the client.
func compactionResult(ctx context.Context, w *writer, seq uint64) (CompactResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	from := seq + 1
	for {
		sub, err := w.Subscribe(ctx, from)
		if err != nil {
			return CompactResult{}, err
		}
		for e := range sub.Entries() {
			from = e.Seq + 1
			if answer, ok := loop.AnswerToCompaction(e); ok {
				return resultOf(answer)
			}
		}
		// A reader that falls behind starts again from where it was.
		err = sub.Err()
		if errors.Is(err, sessionlog.ErrGap) {
			continue
		}
		if err == nil {
			err = cmp.Or(ctx.Err(), errors.New("the session's log closed"))
		}
		return CompactResult{}, err
	}
}

func resultOf(answer loop.CompactionAnswer) (CompactResult, error) {
	if answer.Failed != "" {
		return CompactResult{}, fail(rpcServerError, CodeCompactionFailed, "%s", answer.Failed)
	}
	if c := answer.Compaction; c != nil {
		return CompactResult{Compacted: true, TokensBefore: c.TokensBefore, TokensAfter: c.TokensAfter}, nil
	}
	return CompactResult{}, nil
}

// sessionCancel ends a session and everything below it: see Server.cancelTree. A
// wrapped session can't be one's child, so only the one named needs checking.
func (c *call) sessionCancel(p CancelParams) (CancelResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return CancelResult{}, err
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return CancelResult{}, err
	}
	if meta.Kind != nativeKind && !meta.Headless && c.s.alive(meta, nil) {
		return CancelResult{}, fail(rpcServerError, CodeNotNative, "%s", stopRefused(meta, true))
	}
	cancelled, err := c.s.cancelTree(c.ctx, p.SessionID, key)
	if err != nil {
		return CancelResult{}, err
	}
	return CancelResult{Cancelled: cancelled}, nil
}

// sessionGrantFolder logs a folder grant. One that widens a tainted session's folders
// needs a token, as a network grant does, and so does any grant that was planned
// against folder grants a later one has changed, since the plan no longer says what
// it gives. Both are checked in the step that appends it.
func (c *call) sessionGrantFolder(p GrantFolderParams) (SeqResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return SeqResult{}, err
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return SeqResult{}, err
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return SeqResult{}, err
	}
	defer c.s.hub.done(l)
	plan, err := c.s.cfg.Projects.PlanFolderGrant(c.ctx, p.SessionID, key, p.Path, p.Access)
	if err != nil || plan.Seq != 0 {
		return SeqResult{plan.Seq}, err
	}
	g := guardNone
	if p.Token == "" || !c.holdsToken(p.Token) {
		g = folderGrantGuard(plan.After)
		if plan.Widens {
			g = guardCleanGrant
		}
		// A child only hears of a parent's taint when it looks, so look.
		if err := c.s.inherit(c.ctx, meta); err != nil {
			return SeqResult{}, err
		}
	}
	// The notice takes the grant's guard, so a refused grant leaves none.
	if plan.Notice != nil {
		if _, err := l.w.once(c.ctx, *plan.Notice, g); err != nil {
			return SeqResult{}, err
		}
	}
	seq, err := l.w.once(c.ctx, plan.Grant, g)
	return SeqResult{seq}, err
}

// modelAllowed refuses a model the organization's policy doesn't allow a session in
// project to run on. An empty model is for whoever runs the session to say.
func (c *call) modelAllowed(project event.ProjectID, model string) error {
	if model == "" || c.s.cfg.ModelAllowed == nil {
		return nil
	}
	if err := c.s.cfg.ModelAllowed(project, model); err != nil {
		return fail(rpcServerError, CodeNotPermitted, "%v", err)
	}
	return nil
}

func (c *call) sessionGrantNetwork(p GrantNetworkParams) (SeqResult, error) {
	if p.Allow && c.s.cfg.NetworkAllowed != nil {
		if err := c.s.cfg.NetworkAllowed(); err != nil {
			return SeqResult{}, fail(rpcServerError, CodeNotPermitted, "%v", err)
		}
	}
	return c.grantSandbox(p.SessionID, p.ClientMsgID, p.Token, event.NetworkGrant{Allow: p.Allow})
}

func (c *call) sessionGrantGitWrite(p GrantGitWriteParams) (SeqResult, error) {
	return c.grantSandbox(p.SessionID, p.ClientMsgID, p.Token, event.GitWriteGrant{Allow: p.Allow})
}

// grantSandbox logs a grant that the session's sandbox reads before its next
// command, as it does a folder grant. Only a native session has that sandbox: a
// wrapped agent's is its own. A grant that opens something on a tainted session
// needs a token, as a yes to its approvals does, checked in the step that appends
// it so a mark landing just now counts.
func (c *call) grantSandbox(id event.SessionID, clientMsgID, token string, grant event.Body) (SeqResult, error) {
	key, err := c.key(clientMsgID)
	if err != nil {
		return SeqResult{}, err
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, id)
	if err != nil {
		return SeqResult{}, err
	}
	if meta.Kind != nativeKind {
		return SeqResult{}, fail(rpcServerError, CodeNotNative, "only a native session runs commands in omni's sandbox: a wrapped agent's network and git access are its own")
	}
	g := guardNone
	if token == "" || !c.holdsToken(token) {
		g = guardCleanGrant
		// A child only hears of a parent's taint when it looks, so look.
		if err := c.s.inherit(c.ctx, meta); err != nil {
			return SeqResult{}, err
		}
	}
	l, err := c.s.hub.use(c.ctx, id)
	if err != nil {
		return SeqResult{}, err
	}
	defer c.s.hub.done(l)
	seq, err := l.w.once(c.ctx, event.Item{ID: itemIDFor(key), Body: grant}, g)
	return SeqResult{seq}, err
}

func (s *Server) device() string {
	if s.cfg.Names != nil {
		return s.cfg.Names.Device()
	}
	return s.cfg.Device
}

// named adds to a session what it's called now, which the log can't say, so nothing
// about a name has to be replayed. A session given no name here keeps any title it
// came with, a child's task for one, as that says what it is and not how to reach it.
func (s *Server) named(out Session) Session {
	out.Watchers = s.watching.of(out.ID)
	if s.cfg.Names == nil {
		return out
	}
	name, addr := s.cfg.Names.Of(out.ID, out.ProjectID)
	out.Address = addr
	if name != "" {
		out.Name, out.Title = name, Title{Text: name, Source: TitleName}
	}
	return out
}

// checkName refuses a session that couldn't have this ID and name: the ID of one
// that was deleted, which a key coming back would otherwise bring back to life under
// an address that says gone, or a name that isn't free.
func (s *Server) checkName(id event.SessionID, name string) error {
	if s.cfg.Names == nil {
		return nil
	}
	return s.cfg.Names.Check(id, name)
}

func (c *call) names() (Names, error) {
	if c.s.cfg.Names == nil {
		return nil, notServed("this daemon has no names")
	}
	return c.s.cfg.Names, nil
}

// sessionRename changes what a session is called. It writes nothing to the session,
// so a running one needn't be asked, and it's idempotent, so it takes no clientMsgId.
func (c *call) sessionRename(p RenameSessionParams) (SessionResult, error) {
	names, err := c.names()
	if err != nil {
		return SessionResult{}, err
	}
	if p.Name == "" {
		return SessionResult{}, invalidParams("name is required")
	}
	if _, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID); err != nil {
		return SessionResult{}, err
	}
	c.s.createMu.Lock()
	err = names.Name(p.SessionID, p.Name)
	c.s.createMu.Unlock()
	if err != nil {
		return SessionResult{}, err
	}
	c.s.roster.touch(p.SessionID)
	s, err := c.sessionByID(p.SessionID)
	return SessionResult{s}, err
}

// sessionResolve answers what an address means, or says it's gone.
func (c *call) sessionResolve(p ResolveAddressParams) (SessionResult, error) {
	names, err := c.names()
	if err != nil {
		return SessionResult{}, err
	}
	id, err := names.Resolve(c.ctx, p.Address)
	// A scoped client is answered the same way for an address it may not see as for
	// one that names nothing, or names something gone.
	if c.c.scoped() && (err != nil || !c.c.sessionMay(id, grantObserve)) {
		return SessionResult{}, fail(rpcServerError, CodeNotPermitted, "session not shared")
	}
	if err != nil {
		return SessionResult{}, err
	}
	s, err := c.sessionByID(id)
	return SessionResult{s}, err
}

// sessionDelete removes a session and every session below it, for good, and
// tombstones their addresses. Only the top of a tree can be deleted, since a parent's
// log goes on referring to its children. Nothing may be running or following any of
// them: a hold on each, taken before anything changes, is what proves it. The
// tombstones go down first, so that dying part way leaves an address that says gone
// and a session a second delete finishes, never an address that says nothing.
//
// Worktrees of its children stay where they are, in the repository: what's in them
// may be the only copy.
func (c *call) sessionDelete(p SessionRef) (Empty, error) {
	names, err := c.names()
	if err != nil {
		return Empty{}, err
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return Empty{}, err
	}
	if meta.Parent != nil {
		_, err := c.s.cfg.Sessions.Get(c.ctx, meta.Parent.Session)
		if !errors.Is(err, sessionlog.ErrNotFound) {
			return Empty{}, invalidParams("session %s is part of %s: delete that one", meta.ID, meta.Parent.Session)
		}
	}
	all, err := c.s.cfg.Sessions.List(c.ctx, event.SessionFilter{})
	if err != nil {
		return Empty{}, err
	}
	return Empty{}, c.removeTree(names, subtree(meta, all))
}

// removeTree deletes a tree of sessions, top first in tree, for good. Nothing may be
// running or following any of them: a hold on each, taken before anything changes,
// is what proves it, and without every hold nothing changes.
func (c *call) removeTree(names Names, tree []event.SessionMeta) error {
	holds := make([]sessionlog.Hold, 0, len(tree))
	defer func() {
		for _, h := range holds {
			h.Release()
		}
	}()
	buried := make(map[event.SessionID]event.ProjectID, len(tree))
	for _, m := range tree {
		h, err := c.s.cfg.Sessions.Hold(c.ctx, m.ID)
		if errors.Is(err, sessionlog.ErrLeaseHeld) {
			return fail(rpcServerError, CodeSessionBusy, "session %s is in use: stop whatever is running or following it", m.ID)
		}
		if err != nil {
			return err
		}
		holds = append(holds, h)
		buried[m.ID] = m.ProjectID
	}
	if err := names.Bury(buried); err != nil {
		return err
	}
	// Children first, so that dying part way never leaves a child with no parent to
	// find it from.
	for i, h := range slices.Backward(holds) {
		if err := h.Delete(); err != nil {
			return err
		}
		c.s.hub.forget(tree[i].ID)
		c.s.roster.touch(tree[i].ID)
		c.s.removeScratch(tree[i].ID)
		sessionlog.CrashPoint("gc.deleted")
	}
	return nil
}

// subtree is a session and everything below it, each after its parent.
func subtree(top event.SessionMeta, all []event.SessionMeta) []event.SessionMeta {
	out := []event.SessionMeta{top}
	for i := 0; i < len(out); i++ {
		for _, m := range all {
			if m.Parent != nil && m.Parent.Session == out[i].ID {
				out = append(out, m)
			}
		}
	}
	return out
}

func (c *call) projectList(p ListProjectsParams) (ListProjectsResult, error) {
	projects, next, err := c.s.cfg.Projects.ListProjects(p.Limit, p.Cursor)
	if err != nil {
		return ListProjectsResult{}, err
	}
	if projects == nil {
		projects = []project.Project{}
	}
	return ListProjectsResult{Projects: projects, NextCursor: next}, nil
}

func (c *call) projectGet(p ProjectRef) (ProjectResult, error) {
	found, err := c.s.cfg.Projects.GetProject(p.ProjectID)
	return ProjectResult{found}, err
}

func (c *call) projectResolve(p ResolveParams) (ResolveResult, error) {
	if !filepath.IsAbs(p.Path) {
		return ResolveResult{}, invalidParams("path %q is not absolute", p.Path)
	}
	found, err := c.s.cfg.Projects.ResolveProject(p.Path)
	return ResolveResult{found}, err
}

func (c *call) projectCreate(p CreateProjectParams) (ProjectResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return ProjectResult{}, err
	}
	made, err := c.s.cfg.Projects.CreateProject(key, p.Name, p.Folders)
	return ProjectResult{made}, err
}

func (c *call) projectUpdate(p UpdateProjectParams) (ProjectResult, error) {
	updated, err := c.s.cfg.Projects.UpdateProject(p.ProjectID, project.Update{
		Name:      p.Name,
		Folders:   p.Folders,
		Defaults:  p.Defaults,
		Confirmed: p.Confirm,
		By:        c.c.identity,
	})
	return ProjectResult{updated}, err
}

// projectRemove deletes a project and its browser profile. Its sessions have to be
// deleted first: each stores the project's ID, and none should be left naming one
// that is gone.
func (c *call) projectRemove(p ProjectRef) (Empty, error) {
	if c.s.cfg.Skills != nil {
		has, err := c.s.cfg.Skills.HasSkills(p.ProjectID)
		if err != nil {
			return Empty{}, err
		}
		if has {
			return Empty{}, fail(rpcServerError, CodeNotPermitted, "purge this workspace's recorded skills from your terminal with omni skill purge before removing the workspace")
		}
	}
	return Empty{}, c.s.cfg.Projects.RemoveProject(skillstore.EmptyRemovalContext(c.ctx), p.ProjectID)
}

// projectClearBrowser deletes a project's browser profile, signing it out of
// everything. A session using the browser has to stop first.
func (c *call) projectClearBrowser(p ProjectRef) (Empty, error) {
	return Empty{}, c.s.cfg.Projects.ClearBrowser(p.ProjectID)
}

// eachSession calls fn on the sessions in scope until it returns true: one if id
// is set, or else all of them, with the ones open here first, because that's where
// anything current is. It reads summaries, not logs, so it costs the same however
// long the logs are.
func (c *call) eachSession(id event.SessionID, fn func(event.SessionMeta, *fold) bool) error {
	if id != "" {
		sum, err := c.s.sums.latest(c.ctx, id)
		if err != nil {
			return err
		}
		f, _ := c.look(sum, c.s.hub.stuck(sum.meta.ID))
		fn(sum.meta, f)
		return nil
	}
	sums, err := c.s.sums.all(c.ctx)
	if err != nil {
		return err
	}
	sums = slices.Clone(sums)
	slices.SortStableFunc(sums, func(a, b *summary) int {
		return c.openRank(a.meta.ID) - c.openRank(b.meta.ID)
	})
	for _, sum := range sums {
		grant := grantObserve
		if strings.HasPrefix(c.method, "approval.") {
			grant = grantApproval
		}
		if !c.c.sessionMay(sum.meta.ID, grant) {
			continue
		}
		f, _ := c.look(sum, c.s.hub.stuck(sum.meta.ID))
		if fn(sum.meta, f) {
			return nil
		}
	}
	return nil
}

func (c *call) openRank(id event.SessionID) int {
	if c.s.hub.writerOf(id) != nil {
		return 0
	}
	return 1
}

func (c *call) approvalList(p ListApprovalsParams) (ListApprovalsResult, error) {
	out := ListApprovalsResult{Approvals: []PendingApproval{}}
	err := c.eachSession(p.SessionID, func(meta event.SessionMeta, f *fold) bool {
		var pending []PendingApproval
		for _, r := range f.pending {
			pending = append(pending, c.s.pendingOf(meta.ID, r))
		}
		out.Approvals = append(out.Approvals, c.c.shownPending(pending)...)
		return false
	})
	return out, err
}

// mayTell says whether a decision may carry words to the agent. They reach it as the
// person's, so they come only with a no, and only from a client on this device's own
// socket that no session started: not a shared or remote one, and not an agent's
// command answering its own request.
func (c *call) mayTell(p DecideParams) error {
	switch {
	case p.Decision != event.RejectOnce && p.Decision != event.RejectAlways:
		return invalidParams("only a no carries a message")
	case len(p.Message) > event.MaxDecisionMessage:
		return invalidParams("message is over %d bytes", event.MaxDecisionMessage)
	case !utf8.ValidString(p.Message) || strings.TrimSpace(p.Message) == "":
		return invalidParams("message isn't text")
	}
	return c.personsOwn("send words with a no")
}

// mayStop says whether a no may ask the agent to stop. The agent and the person are
// told the person asked it, so it comes from the clients words do. Only omni's own loop
// can hold an agent to it, and a child's stop would leave its parent to try again, so
// it is for a native session that is nobody's child.
func (c *call) mayStop(p DecideParams, meta event.SessionMeta) error {
	switch {
	case p.Decision != event.RejectOnce && p.Decision != event.RejectAlways:
		return invalidParams("only a no can ask the agent to stop")
	case meta.Kind != event.SessionKind("native"):
		return invalidParams("only omni's own sessions can be asked to stop with a no; stop the turn instead")
	case meta.Parent != nil:
		return invalidParams("a session another one started can't be asked to stop with a no; stop the turn instead")
	}
	return c.personsOwn("ask the agent to stop")
}

// personsOwn refuses what only the person's own client may do: a client on this
// device's own socket that no session started.
func (c *call) personsOwn(what string) error {
	if c.c.remote != nil || c.c.scoped() {
		return fail(rpcServerError, CodeNotPermitted, "only a client on this device's own socket can %s", what)
	}
	if err := c.outsideSessions(); err != nil {
		return fail(rpcServerError, CodeNotPermitted, "%s, so it can't %s", err, what)
	}
	return nil
}

// saysYes is an answer that is more than a plain no this once: a yes, a form's
// answer, a standing answer (reject_always included) or a change to policy. An
// option this doesn't know is taken for a yes.
func saysYes(p DecideParams) bool {
	return !plainNo(event.ApprovalDecision{Decision: p.Decision, Response: p.Response}) || len(p.AmendPolicy) > 0
}

// maxResponseBytes is the most a person's answer to a form can take on the log.
const maxResponseBytes = 64 << 10

// approvalDecide lets the writer settle it: the check and the append are one step,
// so of any number of clients answering at once exactly one gets a seq. Nothing makes
// an approval ID unique across sessions, and a fork copies them, so without a
// sessionId it has to be the only session that knows the ID: a guess could answer a
// question another session asked. A yes to a tainted session's needs a token, checked
// in that same step, so a mark landing just now counts.
func (c *call) approvalDecide(p DecideParams) (SeqResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return SeqResult{}, err
	}
	if p.Decision == "" {
		return SeqResult{}, invalidParams("decision is required")
	}
	if len(p.Response) > maxResponseBytes {
		return SeqResult{}, invalidParams("response is over %d bytes", maxResponseBytes)
	}
	// A form's answer goes to the MCP server that asked, and through it to the run,
	// as content nobody here vouched for. A named client's word can't be that; the
	// person's, on a device marked theirs, can.
	if c.c.taints() && len(p.Response) > 0 {
		return SeqResult{}, fail(rpcServerError, CodeNotPermitted, "a named client can't answer a form")
	}
	// Nor can any client from elsewhere leave a standing yes behind, or change policy:
	// that is this device's configuration, which sharing never gives. It answers once.
	if c.c.scoped() && (p.Decision == event.AllowAlways || len(p.AmendPolicy) > 0) {
		return SeqResult{}, fail(rpcServerError, CodeNotPermitted, "a named client can only answer this once")
	}
	if p.Message != "" {
		if err := c.mayTell(p); err != nil {
			return SeqResult{}, err
		}
	}
	var session event.SessionID
	var found event.SessionMeta
	var waiting *event.ApprovalRequest
	ambiguous := false
	err = c.eachSession(p.SessionID, func(meta event.SessionMeta, f *fold) bool {
		_, decided := f.decided[p.ApprovalID]
		i := slices.IndexFunc(f.pending, func(r event.ApprovalRequest) bool { return r.ApprovalID == p.ApprovalID })
		if !decided && i < 0 {
			return false
		}
		if session != "" {
			ambiguous = true
			return true
		}
		session, found = meta.ID, meta
		if i >= 0 && !decided {
			r := f.pending[i]
			waiting = &r
		}
		return false
	})
	if err != nil {
		return SeqResult{}, err
	}
	if ambiguous {
		return SeqResult{}, invalidParams("more than one session has approval %q: name a sessionId", p.ApprovalID)
	}
	if session == "" {
		return SeqResult{}, fail(rpcServerError, CodeNotFound, "no approval %q", p.ApprovalID)
	}
	if p.Stop {
		if err := c.mayStop(p, found); err != nil {
			return SeqResult{}, err
		}
	}
	// With a digest, the answer goes in only for the request it names, in the same
	// step as the write: omni approve sends one, so a request that has taken the same
	// ID since it was listed is refused, not answered.
	var hash string
	if p.RequestDigest != "" && waiting != nil {
		if !c.s.sameRequest(found.ID, *waiting, p.RequestDigest) {
			return SeqResult{}, fail(rpcServerError, CodeNotPermitted, "this approval's request changed after it was shown: look at it again")
		}
		hash = requestHash(*waiting)
	}
	person := p.Token != "" && c.holdsToken(p.Token)
	// Every client is shown typed text withheld: a token's yes is a person's at a
	// terminal, and one without a token is any client's, in a clean session too. A yes
	// to typing nobody read would be given unseen. omni's own dialog (approval.confirm)
	// shows the text whole, so that yes is given there, clean session or not.
	if strings.HasPrefix(string(p.Decision), "allow") && waiting != nil && typesWithheld(*waiting) {
		return SeqResult{}, fail(rpcServerError, CodeNotPermitted, "this step types text that isn't shown here: allow it in omni's app, which shows the text whole, or reject it")
	}
	g := decisionGuard(person, hash)
	if !person {
		// A child only hears of a parent's taint when it looks, so look.
		if err := c.s.inherit(c.ctx, found); err != nil {
			return SeqResult{}, err
		}
	}
	l, err := c.s.hub.use(c.ctx, session)
	if err != nil {
		return SeqResult{}, err
	}
	defer c.s.hub.done(l)
	// A yes is the person's alone: a program a session started (an agent's command,
	// or something it left behind) may not give one, to its own session or any other,
	// tainted or clean. The session is marked, as for its messages, and the yes is
	// refused. A client on a terminal a session runs on is refused too, as it can't
	// be told from such a program, but marks nothing: it may be the person's own
	// shell, with a wrapped agent suspended or running in the background. A plain no only stops, so it stays anyone's here. Every client on
	// this device's sockets is looked at, a named one and the sharing socket's too:
	// a session's program may hold a client's credential. Only a relay's connection, which has no process
	// here, is left to the limits above. The token and approval.confirm refuse such
	// a program already.
	if c.c.remote == nil && saysYes(p) {
		why, err := c.sessionReach()
		if err != nil {
			return SeqResult{}, fail(rpcServerError, CodeNotPermitted, "%s, so omni can't tell whether this yes is the person's", err)
		}
		if why == reachTerminal {
			return SeqResult{}, fail(rpcServerError, CodeNotPermitted, "%s, so omni can't tell this yes is yours: answer in the omni app, or from a terminal no session runs on", why)
		}
		if why != "" {
			taint := event.Taint{Reason: "a yes to an approval from a program a session started", Source: fmt.Sprintf("process %d: %s", c.c.reachPid(), why), By: event.TaintPeer, Via: event.TaintViaMessage}
			if err := l.w.SetTaint(c.ctx, taint); err != nil {
				return SeqResult{}, err
			}
			return SeqResult{}, fail(rpcServerError, CodeNotPermitted, "%s", personOnlyReason)
		}
	}
	item := event.Item{ID: itemIDFor(key), Body: event.ApprovalDecision{
		ApprovalID: p.ApprovalID,
		Decision:   p.Decision,
		By:         c.c.identity,
		Response:   p.Response,
		Message:    p.Message,
		Stop:       p.Stop,
	}}
	seq, err := c.s.writeWakeDecision(c.ctx, l, item, g)
	if err != nil {
		return SeqResult{}, err
	}
	return SeqResult{seq}, nil
}

func (c *call) taskList(p ListTasksParams) (ListTasksResult, error) {
	out := ListTasksResult{Tasks: []event.Task{}}
	err := c.eachSession(p.SessionID, func(meta event.SessionMeta, f *fold) bool {
		for _, t := range f.tasks {
			if event.TaskState(p.State) == t.State || (p.State == "" && !event.TaskFinished(t.State)) {
				t.SessionID = meta.ID
				out.Tasks = append(out.Tasks, t)
			}
		}
		return false
	})
	return out, err
}

// findTask finds a task and the session it belongs to. An ID is only unique within a
// session, and a fork copies a task's history without the task, so one still going
// comes first.
func (c *call) findTask(id event.TaskID) (event.Task, event.SessionID, error) {
	var found *event.Task
	var owner event.SessionID
	err := c.eachSession("", func(meta event.SessionMeta, f *fold) bool {
		i := slices.IndexFunc(f.tasks, func(t event.Task) bool { return t.TaskID == id })
		if i < 0 {
			return false
		}
		found, owner = &f.tasks[i], meta.ID
		return !event.TaskFinished(found.State)
	})
	if err != nil {
		return event.Task{}, "", err
	}
	if found == nil {
		return event.Task{}, "", fail(rpcServerError, CodeNotFound, "no task %q", id)
	}
	return *found, owner, nil
}

func (c *call) taskGet(p TaskRef) (TaskResult, error) {
	t, owner, err := c.findTask(p.TaskID)
	t.SessionID = owner
	return TaskResult{t}, err
}

// processOf finds the table a task's process is in. A task can only be acted on while
// a run has it: nothing outlives that but its output.
func (c *call) processOf(id event.TaskID) (*tools.Processes, error) {
	_, owner, err := c.findTask(id)
	if err != nil {
		return nil, err
	}
	c.s.mu.Lock()
	table := c.s.tasks[owner]
	c.s.mu.Unlock()
	if table == nil {
		return nil, noProcess(id)
	}
	return table, nil
}

func noProcess(id event.TaskID) error {
	return fail(rpcServerError, CodeNotFound, "task %q has no process on this daemon", id)
}

// taskError says why a process couldn't be reached. ErrNoStdin and the like are about
// the task, which a client can't fix by asking again.
func taskError(id event.TaskID, err error) error {
	switch {
	case errors.Is(err, tools.ErrNoTask), errors.Is(err, tools.ErrTaskEnded):
		return noProcess(id)
	case errors.Is(err, tools.ErrStdinReused):
		return fail(rpcServerError, CodeClientMsgReuse, "%v", err)
	case errors.Is(err, tools.ErrNoStdin), errors.Is(err, tools.ErrStdinStuck):
		return fail(rpcServerError, CodeNotPermitted, "task %q: %v", id, err)
	}
	return err
}

// taskCancel kills a task's process, which can take its grace period, so it answers
// when it's done without holding the connection.
func (c *call) taskCancel(p TaskRef) (Empty, error) {
	table, err := c.processOf(p.TaskID)
	if err != nil {
		return Empty{}, err
	}
	c.later = func() (any, error) {
		_, err := table.Kill(p.TaskID, false)
		return Empty{}, taskError(p.TaskID, err)
	}
	return Empty{}, nil
}

// taskWriteStdin writes to a task's process. A retry is told by its key, and this table
// is the only place that needs to know: a write can't outlive the process it went to.
func (c *call) taskWriteStdin(p WriteStdinParams) (Empty, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return Empty{}, err
	}
	_, owner, err := c.findTask(p.TaskID)
	if err != nil {
		return Empty{}, err
	}
	table, err := c.processOf(p.TaskID)
	if err != nil {
		return Empty{}, err
	}
	// What a program a session started types into a task reaches the run through
	// the task's output, as a peer's words: the task's session is marked first.
	l, err := c.s.hub.use(c.ctx, owner)
	if err != nil {
		return Empty{}, err
	}
	defer c.s.hub.done(l)
	if err := c.markInput(l, "task input"); err != nil {
		return Empty{}, err
	}
	return Empty{}, taskError(p.TaskID, table.Write(p.TaskID, key, p.Data))
}

// taskReadOutput reads a task's output, which stays readable once the process has gone.
func (c *call) taskReadOutput(p ReadOutputParams) (ReadOutputResult, error) {
	_, owner, err := c.findTask(p.TaskID)
	if err != nil {
		return ReadOutputResult{}, err
	}
	outputs, ok := c.s.cfg.Native.(TaskOutputs)
	if !ok {
		return ReadOutputResult{}, noProcess(p.TaskID)
	}
	limit := p.Limit
	if limit <= 0 || limit > maxTaskRead {
		limit = maxTaskRead
	}
	out, err := outputs.TaskOutput(owner, p.TaskID, p.Offset, limit)
	if err != nil {
		return ReadOutputResult{}, taskError(p.TaskID, err)
	}
	return ReadOutputResult{Data: out.Text, NextOffset: out.Next}, nil
}

// reservedClientName reports whether name would read as the daemon itself.
func reservedClientName(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), event.DecidedByOmni)
}

// typesWithheld says a request types text, or may send text typed before, that its
// consequence withholds from view.
func typesWithheld(r event.ApprovalRequest) bool {
	c := r.Subject.Consequence
	return c != nil && slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool {
		return (v.Label == event.ValueTyped || v.Label == event.ValueTypedBefore) && event.IsWithheld(v.Value)
	})
}
