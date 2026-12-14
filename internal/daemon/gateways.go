package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/clientcert"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/profile"
	"github.com/ergonlabs-io/omni/internal/provider"
)

var (
	_ api.Gateways     = (*Settings)(nil)
	_ api.GatewayNames = (*Settings)(nil)
)

// gatewayNotes are what a person should know before picking one. Each is true of
// what the daemon does.
var gatewayNotes = []string{
	"Only omni's own sessions use a gateway. Claude Code and Codex keep their own sign-in and send prompts where they always did.",
	"Choosing a gateway applies to new sessions. An open session moves to it the next time it starts up.",
	"Removing a gateway, or stopping using it, stops open sessions too: nothing more goes to it, and their next message is refused and says why.",
}

// gatewayHold is the hold, for someone setting up a gateway.
const gatewayHold = "A gateway works on a key you save for it here. One that gets its key from a program, a client certificate or omni.conf stays saved and uncalled until native sessions' sandbox has had an independent review, or you set native.allow_real_credentials in omni.conf yourself."

// Gateways lists every backend, as a settings page shows them: those a client can
// change and those omni.conf declares.
func (s *Settings) Gateways() api.GatewayListResult {
	got := api.GatewayListResult{Gateways: []api.Gateway{}, Notes: slices.Clone(gatewayNotes)}
	eff, err := s.Readiness.Models.load()
	if err != nil {
		got.Problem = err.Error()
		return got
	}
	stored, err := config.LoadGateways(s.Home)
	if err != nil {
		got.Problem = err.Error()
	}
	model := s.Readiness.Models.Default()
	states := map[string]api.ProviderStatus{}
	for _, p := range providers(eff, model, s.Readiness.Models) {
		states[p.Name] = p
	}
	for _, name := range slices.Sorted(maps.Keys(eff.Backends.V)) {
		b := eff.Backends.V[name]
		g := api.Gateway{
			Name: name, URL: b.BaseURL, Host: hostOf(b.BaseURL), APIStyle: b.APIStyle, AuthScheme: b.AuthScheme,
			Model: b.Model, Models: []string{}, Listed: []string{}, Selected: name == eff.NativeBackend.V,
			Editable: b.Gateway, State: states[name].State, Detail: states[name].Detail,
		}
		switch {
		case b.APIKeyHelper.Source != "":
			g.Credential, g.Helper, g.KeySaved = api.CredentialHelper, b.APIKeyHelper.V[0], true
			if b.Gateway {
				g.HelperArgs = b.APIKeyHelper.V[1:]
			}
		case b.APIKeyEnv != "":
			g.Credential = api.CredentialEnv
			if b.Gateway {
				g.Credential = api.CredentialKey
			}
			_, _, g.KeySaved = eff.BackendSecret(b)
		default:
			g.Credential = api.CredentialNone
		}
		// The one in use runs the default model, which may not be the one saved with it.
		if g.Selected && model != "" {
			g.Model = model
		}
		g.CA, g.ClientCert = b.CAFile.V != "", b.HasClientCert()
		g.Destination = backendDestination(b)
		if st, ok := stored[name]; ok && b.Gateway {
			g.Headers, g.Models, g.Listed = config.HeaderLines(st.Headers), orEmpty(st.Models), orEmpty(st.Listed)
			if !st.ListedAt.IsZero() {
				g.ListedAt = st.ListedAt.UTC().Format(time.RFC3339)
			}
		}
		if l, ok := s.catalog.get(name, backendOrigin(b)); ok {
			g.Prices = modelPrices(l.prices)
		}
		g.ImageModels = imageModels(eff, name, slices.Concat(g.Models, g.Listed))
		got.Gateways = append(got.Gateways, g)
	}
	// What config left out is still in the file, and has to be there to be taken out.
	// Nothing of it is repeated: it's left out for what it holds.
	for _, name := range slices.Sorted(maps.Keys(stored)) {
		if _, ok := eff.Backends.V[name]; !ok && config.CheckGatewayName(name) == nil {
			got.Gateways = append(got.Gateways, api.Gateway{
				Name: name, Models: []string{}, Listed: []string{}, Editable: true, State: api.ProviderUnusable,
				Detail: "omni can't use this gateway as it's saved. Remove it and add it again.",
			})
		}
	}
	got.Destination = destination(eff, model)
	got.RealCredentials = eff.NativeRealCredentials.V
	if slices.ContainsFunc(slices.Collect(maps.Values(eff.Backends.V)), func(b config.Backend) bool { return heldBackend(eff, b) != nil }) {
		got.Hold = gatewayHold
	}
	switch {
	case config.SetByPerson(s.Home, eff.NativeBackend):
		got.Locked = fmt.Sprintf("native.backend is set at %s, which wins: change it there", eff.NativeBackend.Source)
	case config.SetByPerson(s.Home, eff.NativeModel):
		got.Locked = fmt.Sprintf("native.model is set at %s, which wins: change it there", eff.NativeModel.Source)
	}
	return got
}

// imageModels are those of a backend's models that are shown pictures, as a session
// on each would be, in the order given.
func imageModels(eff *config.Effective, backend string, models []string) []string {
	var got []string
	for _, m := range models {
		if takesImages(eff, backend, m) {
			got = append(got, m)
		}
	}
	return got
}

// takesImages says whether a session on a backend's model would be shown pictures.
func takesImages(eff *config.Effective, backend, model string) bool {
	if said := eff.TakesImages(backend, model); said != nil {
		return *said
	}
	return provider.TakesImages(model)
}

// modelPrices is what a list said its models cost, as a client is told it.
func modelPrices(said map[string]provider.ModelPrice) map[string]api.ModelPrice {
	if len(said) == 0 {
		return nil
	}
	got := make(map[string]api.ModelPrice, len(said))
	for model, p := range said {
		got[model] = api.ModelPrice{Input: p.Input, Output: p.Output}
	}
	return got
}

func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// SaveGateway adds a gateway or changes one. It holds no key, and what keeps it from
// being a way to take one is this: the name of the variable isn't the client's to
// pick, so a gateway only ever has a key it was given, and a key doesn't follow a
// gateway to another server. Saving sends nothing and selects nothing.
func (s *Settings) SaveGateway(p api.GatewaySaveParams) (api.Gateway, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	gatewayMoving.Lock()
	defer gatewayMoving.Unlock()
	eff, err := s.Readiness.Models.load()
	if err != nil {
		return api.Gateway{}, err
	}
	stored, err := config.LoadGateways(s.Home)
	if err != nil {
		return api.Gateway{}, err
	}
	g, err := s.checkGateway(p, eff, stored)
	if err != nil {
		return api.Gateway{}, err
	}
	old, had := stored[p.Name]
	// The key goes first: a failure either way has to leave no key at the new address.
	// One already there when a gateway is new was given for something else.
	if g.APIKeyEnv == "" || !had || !config.SameOrigin(old.BaseURL, g.BaseURL) {
		if err := config.RemoveCredential(s.Home, config.GatewayKeyEnv(p.Name)); err != nil {
			return api.Gateway{}, err
		}
	}
	if !config.SameOrigin(old.BaseURL, g.BaseURL) {
		s.Readiness.Models.Helpers.Forget(p.Name)
		// A CA vouches for whatever it signed, and a certificate was given for that
		// server: neither follows a gateway to another, as a key doesn't.
		if err := config.RemoveGatewayCerts(s.Home, p.Name); err != nil {
			return api.Gateway{}, err
		}
	} else {
		g.CA, g.ClientCert = old.CA, old.ClientCert
	}
	stored[p.Name] = g
	if err := config.SaveGateways(s.Home, stored); err != nil {
		return api.Gateway{}, err
	}
	return s.listed(p.Name), nil
}

// SetGatewayKey gives a gateway its key. Nothing is called, and while real credentials
// are held the key stays unused.
func (s *Settings) SetGatewayKey(p api.GatewayKeyParams) (api.Gateway, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, err := config.LoadGateways(s.Home)
	if err != nil {
		return api.Gateway{}, err
	}
	g, ok := stored[p.Name]
	if !ok {
		return api.Gateway{}, fmt.Errorf("%w: there's no gateway called %s", api.ErrBadSetting, p.Name)
	}
	if g.APIKeyEnv == "" {
		return api.Gateway{}, fmt.Errorf("%w: %s doesn't take a saved key: change how it gets one first", api.ErrBadSetting, p.Name)
	}
	if err := config.CheckGatewayKey(p.Key); err != nil {
		return api.Gateway{}, fmt.Errorf("%w: %v", api.ErrBadSetting, err)
	}
	if err := config.SetCredential(s.Home, g.APIKeyEnv, p.Key); err != nil {
		return api.Gateway{}, err
	}
	return s.listed(p.Name), nil
}

// SetGatewayCerts gives a gateway its own CA bundle or client certificate, or takes one
// away. The daemon checks what it was given and writes it to files of its own naming in
// omni's home, so a client never has the daemon read a file of the client's choosing,
// and what a file held never comes back, in an answer or an error. Nothing is called.
func (s *Settings) SetGatewayCerts(p api.GatewayCertsParams) (api.Gateway, error) {
	bad := func(format string, args ...any) (api.Gateway, error) {
		return api.Gateway{}, fmt.Errorf("%w: "+format, append([]any{api.ErrBadSetting}, args...)...)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	gatewayMoving.Lock()
	defer gatewayMoving.Unlock()
	stored, err := config.LoadGateways(s.Home)
	if err != nil {
		return api.Gateway{}, err
	}
	g, ok := stored[p.Name]
	if !ok {
		return bad("there's no gateway called %s", p.Name)
	}
	wantPair := p.ClientCert != "" || p.ClientKey != ""
	switch {
	case p.CA != "" && p.RemoveCA:
		return bad("give a CA bundle or take it away, not both")
	case wantPair && p.RemoveClientCert:
		return bad("give a client certificate or take it away, not both")
	case wantPair && (p.ClientCert == "" || p.ClientKey == ""):
		return bad("a client certificate and its key come together")
	case p.CA == "" && !wantPair && !p.RemoveCA && !p.RemoveClientCert:
		return bad("give a CA bundle, a client certificate and its key, or something to take away")
	case len(p.CA) > maxCertPEM || len(p.ClientCert) > maxCertPEM || len(p.ClientKey) > maxCertPEM:
		return bad("that's too big to be a certificate")
	}
	if p.CA != "" {
		if _, err := clientcert.CACerts([]byte(p.CA)); err != nil {
			return bad("the CA bundle %v", err)
		}
	}
	if wantPair {
		if _, err := clientcert.CheckPair([]byte(p.ClientCert), []byte(p.ClientKey)); err != nil {
			return bad("%v", err)
		}
	}
	// Files before the flags that point at them, so a failure leaves the gateway as it
	// was. A flag goes before its files, so nothing points at a file that's gone.
	if p.CA != "" {
		if err := config.SaveGatewayCert(s.Home, p.Name, config.GatewayCAFile, []byte(p.CA)); err != nil {
			return api.Gateway{}, err
		}
		g.CA = true
	}
	if wantPair {
		// The key and certificate are swapped together as far as two files can be: a
		// handshake that reads one of each fails, and the next reads both.
		if err := config.SaveGatewayCert(s.Home, p.Name, config.GatewayKeyFile, []byte(p.ClientKey)); err != nil {
			return api.Gateway{}, err
		}
		if err := config.SaveGatewayCert(s.Home, p.Name, config.GatewayCertFile, []byte(p.ClientCert)); err != nil {
			return api.Gateway{}, err
		}
		g.ClientCert = true
	}
	g.CA = g.CA && !p.RemoveCA
	g.ClientCert = g.ClientCert && !p.RemoveClientCert
	stored[p.Name] = g
	if err := config.SaveGateways(s.Home, stored); err != nil {
		return api.Gateway{}, err
	}
	var gone []string
	if p.RemoveCA {
		gone = append(gone, config.GatewayCAFile)
	}
	if p.RemoveClientCert {
		gone = append(gone, config.GatewayCertFile, config.GatewayKeyFile)
	}
	if len(gone) > 0 {
		if err := config.RemoveGatewayCerts(s.Home, p.Name, gone...); err != nil {
			return api.Gateway{}, err
		}
	}
	return s.listed(p.Name), nil
}

// maxCertPEM bounds a CA bundle, a certificate chain or a key a client sends.
const maxCertPEM = 1 << 20

// checkGateway turns a save into what's stored. An error is written to be shown, and
// doesn't repeat a URL that held a key.
func (s *Settings) checkGateway(p api.GatewaySaveParams, eff *config.Effective, stored map[string]config.Gateway) (config.Gateway, error) {
	bad := func(err error) (config.Gateway, error) {
		return config.Gateway{}, fmt.Errorf("%w: %v", api.ErrBadSetting, err)
	}
	if err := config.CheckGatewayName(p.Name); err != nil {
		return bad(err)
	}
	old, had := stored[p.Name]
	if b, ok := eff.Backends.V[p.Name]; ok && !b.Gateway {
		return config.Gateway{}, fmt.Errorf("%w: omni.conf declares a backend called %s. Choose another name, or change it there", api.ErrSettingLocked, p.Name)
	}
	if had && !p.Replace {
		return config.Gateway{}, fmt.Errorf("%w: there's already a gateway called %s", api.ErrGatewayTaken, p.Name)
	}
	if !had && p.Replace {
		return config.Gateway{}, fmt.Errorf("%w: there's no gateway called %s", api.ErrBadSetting, p.Name)
	}
	for other := range stored {
		if other != p.Name && config.GatewayKeyEnv(other) == config.GatewayKeyEnv(p.Name) {
			return bad(fmt.Errorf("%s is too close to the name of %s: use another", p.Name, other))
		}
	}
	clean, err := config.CleanGatewayURL(p.URL)
	if err != nil {
		return bad(err)
	}
	if !config.ValidAPIStyle(p.APIStyle) {
		return bad(errors.New(`the API style is "anthropic" or "openai"`))
	}
	if !config.ValidAuthScheme(p.AuthScheme) {
		return bad(fmt.Errorf("a key is sent as %q or %q", config.AuthSchemeAPIKey, config.AuthSchemeBearer))
	}
	headers, err := config.ParseHeaderLines(p.Headers)
	if err != nil {
		return bad(err)
	}
	if err := config.CheckGatewayHeaders(headers); err != nil {
		return bad(err)
	}
	if err := config.CheckGatewayModels(p.Models); err != nil {
		return bad(err)
	}
	if p.Model != "" && !config.ValidModelName(p.Model) {
		return bad(fmt.Errorf("%q can't be a model's name", p.Model))
	}
	g := config.Gateway{
		BaseURL: clean, APIStyle: p.APIStyle, AuthScheme: p.AuthScheme, Headers: headers,
		Model: p.Model, Models: slices.Compact(slices.Sorted(slices.Values(p.Models))),
	}
	if p.APIStyle == provider.FamilyOpenAI {
		g.AuthScheme = "" // an OpenAI-style API has only one way
	}
	sameServer := had && config.SameOrigin(old.BaseURL, clean)
	if sameServer && old.APIStyle == p.APIStyle {
		g.Listed, g.ListedAt, g.Prices = old.Listed, old.ListedAt, old.Prices
		g.ImageModels, g.TextModels = old.ImageModels, old.TextModels
	}
	credential := p.Credential
	if credential == "" {
		switch {
		case !had:
			credential = api.CredentialKey
		case len(old.APIKeyHelper) > 0:
			credential = api.CredentialHelper
		case old.APIKeyEnv == "":
			credential = api.CredentialNone
		default:
			credential = api.CredentialKey
		}
	}
	switch credential {
	case api.CredentialKey:
		g.APIKeyEnv = config.GatewayKeyEnv(p.Name)
	case api.CredentialHelper:
		switch {
		case len(p.Helper) > 0:
			if err := config.CheckGatewayHelper(p.Helper); err != nil {
				return bad(err)
			}
			g.APIKeyHelper = p.Helper
		case sameServer && len(old.APIKeyHelper) > 0:
			g.APIKeyHelper = old.APIKeyHelper
		default:
			return bad(errors.New("say which key helper to use with this address"))
		}
	case api.CredentialNone:
		// A client certificate can be all a gateway takes. It's given after the gateway
		// is saved, so one with a key is changed to none once it has one.
		if !onLoopback(clean) && !(sameServer && old.ClientCert) {
			return bad(errors.New("a gateway on another machine needs a key, a key helper or a client certificate. To use only a client certificate, save it with a key, give it the certificate, then change it to no key"))
		}
	default:
		return bad(fmt.Errorf("%q isn't a way to get a key", p.Credential))
	}
	return g, nil
}

// listed is one gateway as gateway.list says it.
func (s *Settings) listed(name string) api.Gateway {
	for _, g := range s.Gateways().Gateways {
		if g.Name == name {
			return g
		}
	}
	return api.Gateway{Name: name}
}

// TestGateway makes one small call, and says how it went. The call counts as a real
// credential, so the hold stops it before anything reads a key. A failure is an
// answer: what comes back says why, in the daemon's words and never a server's.
func (s *Settings) TestGateway(ctx context.Context, p api.GatewayTestParams) (api.GatewayTestResult, error) {
	got := api.GatewayTestResult{Models: []string{}}
	gatewayMoving.RLock()
	eff, err := s.Readiness.Models.load()
	gatewayMoving.RUnlock()
	if err != nil {
		return got, err
	}
	b, ok := eff.Backends.V[p.Name]
	if !ok {
		return got, fmt.Errorf("%w: there's no gateway called %s", api.ErrBadSetting, p.Name)
	}
	if p.Model != "" && !config.ValidModelName(p.Model) {
		return got, fmt.Errorf("%w: %q can't be a model's name", api.ErrBadSetting, p.Model)
	}
	if hold := heldBackend(eff, b); hold != nil {
		got.ReasonCode, got.Problem = api.GatewayHeld, hold.Error()
		return got, nil
	}
	model := p.Model
	if model == "" {
		model = b.Model
	}
	if model == "" && len(b.Offered) > 0 {
		model = b.Offered[0]
	}
	// The test speaks the style the model would: a gateway can serve two.
	prov, err := provider.NewBackendFor(eff, b, model, s.Readiness.Models.Helpers)
	if err != nil {
		got.ReasonCode, got.Problem = api.GatewayUnusable, err.Error()
		if needsCredential(eff, b.Name) {
			got.ReasonCode, got.Problem = api.GatewayMissing, fmt.Sprintf("%s has no key saved. Enter one and try again.", b.Name)
		}
		return got, nil
	}
	if backendHold(b) != nil && !onGivenKey(eff, b) && s.Logf != nil {
		s.Logf("gateway %s: test call with a real credential, under native.allow_real_credentials", b.Name)
	}
	found := provider.Probe(ctx, prov, model)
	got.Ran, got.Model, got.Listed, got.Status = true, found.Model, found.Listed, found.Status
	got.Models = append(got.Models, found.Models...)
	got.OK = found.Outcome == provider.ProbeOK
	if !got.OK {
		got.ReasonCode, got.Problem = string(found.Outcome), probeWords(b, prov.Family(), found)
	}
	if found.Listed && b.Gateway {
		s.noteListed(b.Name, b.BaseURL, got.Models, found.Prices, found.Images)
	}
	return got, nil
}

// noteListed keeps what a gateway listed, and what it said its models cost, unless the
// gateway has changed meanwhile. Calls are priced by the new list from here on.
// The call may have taken a while, and nothing is locked during it.
func (s *Settings) noteListed(name, base string, models []string, prices map[string]provider.ModelPrice, images map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, err := config.LoadGateways(s.Home)
	if err != nil {
		return
	}
	g, ok := stored[name]
	if !ok || g.BaseURL != base {
		return
	}
	g.Listed, g.ListedAt = models[:min(len(models), maxListedModels)], time.Now().UTC().Truncate(time.Second)
	g.Prices = nil
	for _, m := range g.Listed {
		if p, ok := prices[m]; ok {
			if g.Prices == nil {
				g.Prices = map[string]config.ListedPrice{}
			}
			g.Prices[m] = config.ListedPrice{Input: p.Input, Output: p.Output, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Alias: p.Alias}
		}
	}
	g.ImageModels, g.TextModels = nil, nil
	for _, m := range g.Listed {
		switch takes, said := images[m]; {
		case !said:
		case takes:
			g.ImageModels = append(g.ImageModels, m)
		default:
			g.TextModels = append(g.TextModels, m)
		}
	}
	stored[name] = g
	if err := config.SaveGateways(s.Home, stored); err != nil {
		if s.Logf != nil {
			s.Logf("gateway %s: keeping its models: %v", name, err)
		}
		return
	}
	ledger.UseListedPrices(config.ListedPrices(stored))
}

// maxListedModels is how many of a gateway's models are kept for the picker.
const maxListedModels = 500

// probeWords says what a test found, and what to do. It's made from what omni knows
// and never holds anything a server sent, so nothing here can show a client a key.
func probeWords(b config.Backend, family string, r provider.ProbeResult) string {
	host, style := hostOf(b.BaseURL), styleName(family)
	switch r.Outcome {
	case provider.ProbeUnreachable:
		return fmt.Sprintf("omni couldn't reach %s. Check the URL, and that this machine is on the right network or VPN.", host)
	case provider.ProbeTimeout:
		return fmt.Sprintf("%s didn't answer in time. Check the URL, and that this machine can reach it.", host)
	case provider.ProbeCertificate:
		if b.CAFile.V != "" {
			return fmt.Sprintf("omni doesn't trust %s's certificate, so it sent nothing more. Neither this machine's trusted certificates nor the CA bundle given for %s vouch for it: check the bundle is your company's CA, the one that signed the gateway's certificate, and that the certificate names %s.", host, b.Name, hostOnly(host))
		}
		return fmt.Sprintf("This machine doesn't trust %s's certificate, so omni sent nothing more. If your company runs its own certificate authority, give this gateway its CA bundle (omni gateway certs %s --ca FILE), or add it to this machine's trusted certificates.", host, b.Name)
	case provider.ProbeClientCert:
		if b.HasClientCert() {
			return fmt.Sprintf("%s refused the client certificate omni presented. Check it's the one the gateway expects, that it hasn't expired, and that its key is the one made with it.", host)
		}
		return fmt.Sprintf("%s asks for a client certificate. Give this gateway one with omni gateway certs %s --cert FILE --cert-key FILE.", host, b.Name)
	case provider.ProbeClientCertFile:
		return fmt.Sprintf("omni couldn't present a client certificate to %s, so it sent nothing: %s.", host, strings.TrimSuffix(r.Detail, "."))
	case provider.ProbeNotFound:
		return fmt.Sprintf("Nothing answered at %s. Check the URL: it's the address before /v1.", b.BaseURL)
	case provider.ProbeRedirected:
		return fmt.Sprintf("%s redirected the call. omni doesn't follow a redirect, which would carry the key somewhere else: use the address it sends you to.", host)
	case provider.ProbeWrongStyle:
		return fmt.Sprintf("%s answered, but not as the %s. Try the other API style.", host, style)
	case provider.ProbeBadKey:
		if family == provider.FamilyAnthropic {
			return fmt.Sprintf("%s refused the key. Check it, and check how the gateway wants it sent: as x-api-key, or as Authorization: Bearer.", host)
		}
		return fmt.Sprintf("%s refused the key. Check it, and that it can use this gateway.", host)
	case provider.ProbeKeyHelper:
		return fmt.Sprintf("The key helper %s.", strings.TrimPrefix(r.Detail, fmt.Sprintf("backend %s: api_key_helper ", b.Name)))
	case provider.ProbeBilling:
		return fmt.Sprintf("%s took the key, and says this account is out of credit.", host)
	case provider.ProbeBusy:
		return fmt.Sprintf("%s is too busy to answer, or this key has hit a limit. Try again in a minute.", host)
	case provider.ProbeNoModels:
		if r.Listed {
			return fmt.Sprintf("%s has no models for this key. Add a model by hand if you know its name.", host)
		}
		return fmt.Sprintf("%s can't list its models, so omni has nothing to test with. Add a model by hand and test again.", host)
	case provider.ProbeNoSuchModel:
		return fmt.Sprintf("%s doesn't have the model %s.", host, r.Model)
	case provider.ProbeServerError:
		return fmt.Sprintf("%s failed with HTTP %d. That's the gateway's own error: try again, or ask whoever runs it.", host, r.Status)
	}
	if r.Status != 0 {
		return fmt.Sprintf("%s answered with HTTP %d, which omni can't explain.", host, r.Status)
	}
	return fmt.Sprintf("The call to %s failed, and omni can't say why.", host)
}

func styleName(style string) string {
	if style == provider.FamilyOpenAI {
		return "OpenAI Responses API"
	}
	if style == provider.FamilyAnthropicVertex {
		return "Claude on Vertex AI"
	}
	return "Anthropic Messages API"
}

// RemoveGateway takes a gateway, its key and any selection of it away. A session using
// it sends nothing more: its next request is refused, and its log says why. See
// Models.Gone. The key goes first, so that a failure leaves a gateway to try again on.
func (s *Settings) RemoveGateway(p api.GatewayRef) (api.StatusResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	gatewayMoving.Lock()
	defer gatewayMoving.Unlock()
	eff, err := s.Readiness.Models.load()
	if err != nil {
		return api.StatusResult{}, err
	}
	stored, err := config.LoadGateways(s.Home)
	if err != nil {
		return api.StatusResult{}, err
	}
	g, ok := stored[p.Name]
	if !ok {
		if _, declared := eff.Backends.V[p.Name]; declared {
			return api.StatusResult{}, fmt.Errorf("%w: %s is declared in omni.conf: remove it there", api.ErrSettingLocked, p.Name)
		}
		return api.StatusResult{}, fmt.Errorf("%w: there's no gateway called %s", api.ErrBadSetting, p.Name)
	}
	if eff.NativeBackend.V == p.Name && config.SetByPerson(s.Home, eff.NativeBackend) {
		return api.StatusResult{}, fmt.Errorf("%w: native.backend at %s names %s: change that first", api.ErrSettingLocked, eff.NativeBackend.Source, p.Name)
	}
	if source := s.routeNaming(p.Name); source != "" {
		return api.StatusResult{}, fmt.Errorf("%w: a route at %s names %s: change that first", api.ErrSettingLocked, source, p.Name)
	}
	if g.APIKeyEnv != "" {
		if err := config.RemoveCredential(s.Home, g.APIKeyEnv); err != nil {
			return api.StatusResult{}, err
		}
	}
	if config.CheckGatewayName(p.Name) == nil {
		if err := config.RemoveGatewayCerts(s.Home, p.Name); err != nil {
			return api.StatusResult{}, err
		}
	}
	app, _ := config.LoadApp(s.Home)
	if app.Backend == p.Name {
		app.Backend, app.Model = "", ""
		if err := config.SaveApp(s.Home, app); err != nil {
			return api.StatusResult{}, err
		}
	}
	delete(stored, p.Name)
	if err := config.SaveGateways(s.Home, stored); err != nil {
		return api.StatusResult{}, err
	}
	s.Readiness.Models.Helpers.Forget(p.Name)
	return s.Readiness.Status(), nil
}

// routeNaming says where a person routed an agent to this backend, if they did. Removing
// it would stop that agent launching.
func (s *Settings) routeNaming(name string) string {
	for _, p := range profile.All() {
		eff, err := config.LoadFrom(s.Home, p.Name, config.AgentDefaults{APIStyle: string(p.APIStyle), Upstream: p.Upstream})
		if err != nil {
			continue
		}
		for _, r := range eff.Routes.V {
			if r.Backend == name {
				return r.Source
			}
		}
	}
	return ""
}

// IsGateway reports whether a backend is a gateway, which daemon.setModel needs
// gateway.manage to choose.
func (s *Settings) IsGateway(name string) bool {
	eff, err := s.Readiness.Models.load()
	if err != nil {
		return true // nothing can say it isn't
	}
	return eff.Backends.V[name].Gateway
}

// SelectGateway says where native sessions go. It's daemon.setModel with a gateway's
// own model filled in, and an empty name goes back to no gateway at all.
func (s *Settings) SelectGateway(p api.GatewaySelectParams) (api.StatusResult, error) {
	if p.Name == "" {
		return s.clearGateway()
	}
	eff, err := s.Readiness.Models.load()
	if err != nil {
		return api.StatusResult{}, err
	}
	b, ok := eff.Backends.V[p.Name]
	if !ok {
		return api.StatusResult{}, fmt.Errorf("%w: there's no gateway called %s", api.ErrBadSetting, p.Name)
	}
	model := p.Model
	if model == "" {
		model = b.Model
	}
	if model == "" && len(b.Offered) > 0 {
		model = b.Offered[0]
	}
	if model == "" {
		return api.StatusResult{}, fmt.Errorf("%w: choose a model for %s: test it to list its models, or add one by hand", api.ErrBadSetting, p.Name)
	}
	return s.SetModel(api.SetModelParams{Model: model, Backend: p.Name})
}

func (s *Settings) clearGateway() (api.StatusResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	eff, err := s.Readiness.Models.load()
	if err != nil {
		return api.StatusResult{}, err
	}
	if config.SetByPerson(s.Home, eff.NativeBackend) {
		return api.StatusResult{}, fmt.Errorf("%w: native.backend is set at %s, which wins: change it there", api.ErrSettingLocked, eff.NativeBackend.Source)
	}
	app, _ := config.LoadApp(s.Home)
	if app.Backend == "" {
		return s.Readiness.Status(), nil
	}
	app.Backend, app.Model = "", ""
	if err := config.SaveApp(s.Home, app); err != nil {
		return api.StatusResult{}, err
	}
	return s.Readiness.Status(), nil
}

// destination says where a session of this model's prompts go, as a sentence a
// client shows. It holds a host and no more of a URL.
func destination(eff *config.Effective, model string) *api.Destination {
	name := eff.NativeBackend.V
	if name == "" {
		family, ok := provider.FamilyOf(model)
		if model == "" || !ok {
			return nil
		}
		label := "Anthropic"
		if family == provider.FamilyOpenAI {
			label = "OpenAI"
		}
		return &api.Destination{Kind: "provider", Name: family, Text: fmt.Sprintf("Prompts go to %s's API.", label)}
	}
	b, ok := eff.Backends.V[name]
	if !ok {
		return nil
	}
	return backendDestination(b)
}

func backendDestination(b config.Backend) *api.Destination {
	d := &api.Destination{Kind: "backend", Name: b.Name, Host: hostOf(b.BaseURL)}
	if b.Gateway {
		d.Kind = "gateway"
	}
	if onLoopback(b.BaseURL) {
		d.Kind = "local"
		d.Text = fmt.Sprintf("Prompts go to %s on this machine (%s). What it does with them is up to that server.", b.Name, d.Host)
		return d
	}
	d.Text = fmt.Sprintf("Prompts, the files sessions read and what commands print go to %s (%s). Whoever runs that service can see them, as with any online AI service, and decides where they go next.", b.Name, d.Host)
	if b.Gateway && b.APIKeyEnv != "" {
		d.Text += fmt.Sprintf(" Its key is kept on this computer, in ~/.omni/credentials, and only sent to %s.", d.Host)
	}
	return d
}

// hostOnly is a host:port without its port.
func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}
