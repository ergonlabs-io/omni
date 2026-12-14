package api

import (
	"context"
	"time"
)

// gatewayTestWait bounds a test call. A client's requests are handled one at a time,
// so this holds up the rest of that client's, as mcpAuthWait does.
// It's longer than a key helper may take, so that a slow one gets to say so.
const gatewayTestWait = 45 * time.Second

// How a gateway gets a key.
const (
	CredentialKey    = "key"
	CredentialHelper = "helper"
	CredentialNone   = "none"
	// CredentialEnv is only reported: an omni.conf backend's key from a variable.
	CredentialEnv = "env"
)

// What GatewayTestResult.ReasonCode can be, beyond provider.ProbeOutcome's values.
const (
	GatewayHeld     = "credentials_held"
	GatewayMissing  = "no_key"
	GatewayUnusable = "unusable"
)

// Gateway is one place prompts can go. It has fields for how a key is held and none
// for a key: a key only ever travels in, in gateway.setKey.
type Gateway struct {
	Name       string `json:"name"`
	URL        string `json:"url"`
	Host       string `json:"host"`
	APIStyle   string `json:"apiStyle"`
	AuthScheme string `json:"authScheme,omitempty"`
	// Credential is how it gets a key: "key", "helper", "env" or "none". The set is
	// open.
	Credential string `json:"credential"`
	KeySaved   bool   `json:"keySaved"`         // the key it names can be found
	Helper     string `json:"helper,omitempty"` // the program
	// HelperArgs are its arguments, on a gateway. Nothing here is a key: gateway.save
	// refuses one that looks like it.
	HelperArgs []string `json:"helperArgs,omitempty"`
	// Headers are routing headers. An omni.conf backend's aren't listed: nothing
	// checked what a person put there.
	Headers []string `json:"headers,omitempty"` // each "Name: value"
	Model   string   `json:"model,omitempty"`
	Models  []string `json:"models"` // typed by a person
	Listed  []string `json:"listed"` // what the gateway last listed
	// ListedAt is when, in RFC 3339, if omni knows.
	ListedAt string `json:"listedAt,omitempty"`
	// Prices are list prices for some of the listed models, by name, where the list
	// gave them when this daemon last asked. OpenRouter's does.
	Prices map[string]ModelPrice `json:"prices,omitempty"`
	// ImageModels are those of the typed and listed models that can be shown pictures.
	ImageModels []string `json:"imageModels,omitempty"`
	// Editable is false for a backend declared in omni.conf, which is changed there.
	Editable bool `json:"editable"`
	Selected bool `json:"selected"` // native sessions call this
	// Destination says where prompts would go on this gateway, for a client to show
	// before anyone chooses it.
	Destination *Destination `json:"destination,omitempty"`
	State       string       `json:"state"` // as a provider's in daemon.status
	Detail      string       `json:"detail,omitempty"`
	// CA says it has a CA bundle of its own, which adds to this machine's trusted
	// certificates for it alone. ClientCert says it presents a client certificate,
	// which counts as a real credential. Neither is ever sent back.
	CA         bool `json:"ca"`
	ClientCert bool `json:"clientCert"`
}

// ModelPrice is what a model costs in US dollars per million tokens.
type ModelPrice struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// GatewayListResult is everything a settings page draws.
type GatewayListResult struct {
	Gateways    []Gateway    `json:"gateways"`
	Destination *Destination `json:"destination,omitempty"`
	// Locked says why gateway.select would be refused, if it would be.
	Locked string `json:"locked,omitempty"`
	// RealCredentials is native.allow_real_credentials. Only a person's own omni.conf
	// can set it.
	RealCredentials bool `json:"realCredentials"`
	// Hold says what that means for a gateway, in words to show, while it's off.
	Hold string `json:"hold,omitempty"`
	// Problem says why this can't be everything, in words to show: a file omni can't
	// read means there may be gateways that aren't listed.
	Problem string `json:"problem,omitempty"`
	// Notes are sentences a client shows as they are.
	Notes []string `json:"notes"`
}

// Destination says where a native session's prompts go.
type Destination struct {
	// Kind is "gateway", "backend", "local" (this machine) or "provider". It's open.
	Kind string `json:"kind"`
	Name string `json:"name"`
	Host string `json:"host,omitempty"`
	Text string `json:"text"` // a sentence a client shows as it is
}

// GatewaySaveParams adds a gateway, or with Replace changes one. It's idempotent, so
// it takes no clientMsgId. A key is gateway.setKey's, the one call that holds one.
type GatewaySaveParams struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// APIStyle is the gateway's default.
	APIStyle string `json:"apiStyle"`
	// AuthScheme is how an Anthropic-style gateway wants its key: "x-api-key", the
	// default, or "bearer".
	AuthScheme string `json:"authScheme,omitempty"`
	// Credential is "key", for a key gateway.setKey gives it, "helper" with Helper, or
	// "none". Empty leaves it as it was, and on a new gateway means "key". A key stays
	// only while the gateway stays on the same server, and a helper has to be given
	// again to move.
	Credential string   `json:"credential,omitempty"`
	Helper     []string `json:"helper,omitempty"`
	// Headers are routing headers, each "Name: value", as a person wrote them.
	Headers []string `json:"headers,omitempty"`
	Model   string   `json:"model,omitempty"`
	Models  []string `json:"models,omitempty"`
	Replace bool     `json:"replace,omitempty"`
}

// GatewayKeyParams gives a gateway its key, which goes to ~/.omni/credentials. This
// is the one call a key travels in, and no answer holds one.
type GatewayKeyParams struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// GatewayCertsParams gives a gateway its own CA bundle, or its client certificate and
// key, as PEM. The daemon checks each and keeps it in omni's home, which every sandbox
// hides, and a client never names a file for the daemon to read. A field left empty
// leaves what's there, and the Remove fields take one away. A certificate and its key
// come together. This and gateway.setKey are the calls a credential travels in, and no
// answer holds one. Like a key, they go if the gateway moves to another server.
type GatewayCertsParams struct {
	Name string `json:"name"`
	// CA is one or more PEM CA certificates.
	CA string `json:"ca,omitempty"`
	// ClientCert is a PEM certificate, then any intermediates, and ClientKey its PEM
	// private key with no passphrase.
	ClientCert       string `json:"clientCert,omitempty"`
	ClientKey        string `json:"clientKey,omitempty"`
	RemoveCA         bool   `json:"removeCa,omitempty"`
	RemoveClientCert bool   `json:"removeClientCert,omitempty"`
}

// GatewayRef names a gateway.
type GatewayRef struct {
	Name string `json:"name"`
}

// GatewayTestParams tests a saved gateway, on Model if it's set.
type GatewayTestParams struct {
	Name  string `json:"name"`
	Model string `json:"model,omitempty"`
}

// GatewayTestResult is how a test call went. A failure is an answer, not an error:
// Problem says what happened and what to do, and is shown as it is.
type GatewayTestResult struct {
	OK bool `json:"ok"`
	// Ran is false if nothing was sent, as when real credentials are held.
	Ran bool `json:"ran"`
	// ReasonCode is open. The words are in Problem.
	ReasonCode string   `json:"reasonCode,omitempty"`
	Problem    string   `json:"problem,omitempty"`
	Model      string   `json:"model,omitempty"`      // what the call was made with
	Models     []string `json:"models"`               // what the gateway listed
	Listed     bool     `json:"listed"`               // it can list its models
	Status     int      `json:"httpStatus,omitempty"` // the HTTP status behind Problem
}

// GatewayRefreshResult is what gateway.refresh found: one GET /v1/models, and no model
// call. A failure is an answer, as gateway.test's is, and keeps the saved list.
type GatewayRefreshResult struct {
	// Ran is false if nothing was sent, as when real credentials are held.
	Ran bool `json:"ran"`
	// Listed says the gateway gave a list. A gateway without one keeps the models a
	// person typed, and that isn't a failure: ReasonCode is "no_list".
	Listed     bool     `json:"listed"`
	Models     []string `json:"models"` // what it listed, as saved
	ListedAt   string   `json:"listedAt,omitempty"`
	ReasonCode string   `json:"reasonCode,omitempty"`
	Problem    string   `json:"problem,omitempty"`
}

// GatewaySelectParams sends native sessions to a gateway, on Model, or if it's left
// out on the gateway's own model. An empty Name stops using one.
type GatewaySelectParams struct {
	Name  string `json:"name"`
	Model string `json:"model,omitempty"`
}

// Gateways is what a person can do with inference gateways. An interface because
// the daemon owns config, and imports this package.
type Gateways interface {
	Gateways() GatewayListResult
	SaveGateway(GatewaySaveParams) (Gateway, error)
	SetGatewayKey(GatewayKeyParams) (Gateway, error)
	SetGatewayCerts(GatewayCertsParams) (Gateway, error)
	TestGateway(context.Context, GatewayTestParams) (GatewayTestResult, error)
	RefreshGateway(context.Context, GatewayRef) (GatewayRefreshResult, error)
	RemoveGateway(GatewayRef) (StatusResult, error)
	SelectGateway(GatewaySelectParams) (StatusResult, error)
}

// GatewayNames says whether a backend is a gateway, which daemon.setModel asks.
type GatewayNames interface {
	IsGateway(name string) bool
}

func (c *call) gateways() (Gateways, error) {
	if g, ok := c.s.cfg.Settings.(Gateways); ok {
		return g, nil
	}
	return nil, notServed("this daemon doesn't keep gateways")
}

func (c *call) gatewayList(Empty) (GatewayListResult, error) {
	g, err := c.gateways()
	if err != nil {
		return GatewayListResult{}, err
	}
	return g.Gateways(), nil
}

func (c *call) gatewaySave(p GatewaySaveParams) (Gateway, error) {
	g, err := c.gateways()
	if err != nil {
		return Gateway{}, err
	}
	return g.SaveGateway(p)
}

func (c *call) gatewaySetKey(p GatewayKeyParams) (Gateway, error) {
	g, err := c.gateways()
	if err != nil {
		return Gateway{}, err
	}
	return g.SetGatewayKey(p)
}

func (c *call) gatewaySetCerts(p GatewayCertsParams) (Gateway, error) {
	g, err := c.gateways()
	if err != nil {
		return Gateway{}, err
	}
	return g.SetGatewayCerts(p)
}

func (c *call) gatewayTest(p GatewayTestParams) (GatewayTestResult, error) {
	g, err := c.gateways()
	if err != nil {
		return GatewayTestResult{}, err
	}
	ctx, stop := context.WithTimeout(c.ctx, gatewayTestWait)
	defer stop()
	return g.TestGateway(ctx, p)
}

func (c *call) gatewayRefresh(p GatewayRef) (GatewayRefreshResult, error) {
	g, err := c.gateways()
	if err != nil {
		return GatewayRefreshResult{}, err
	}
	ctx, stop := context.WithTimeout(c.ctx, gatewayTestWait)
	defer stop()
	return g.RefreshGateway(ctx, p)
}

func (c *call) gatewayRemove(p GatewayRef) (StatusResult, error) {
	g, err := c.gateways()
	if err != nil {
		return StatusResult{}, err
	}
	return g.RemoveGateway(p)
}

func (c *call) gatewaySelect(p GatewaySelectParams) (StatusResult, error) {
	g, err := c.gateways()
	if err != nil {
		return StatusResult{}, err
	}
	return g.SelectGateway(p)
}
