package config

import (
	"fmt"
	"maps"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/clientcert"
)

// CodexChatGPTUpstream is Codex's default endpoint for ChatGPT logins.
const CodexChatGPTUpstream = "https://chatgpt.com/backend-api/codex"

// credentialPatterns match the key shapes internal-docs/08-configuration.md
// §Security calls out by name: an Anthropic API key ("sk-ant-..."), a
// generic OpenAI-style secret key ("sk-..."), and a bearer token. Config
// values are never credentials — they come from the environment or the
// agent's own auth — so any match is rejected wherever it appears.
var credentialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{6,}`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}\b`),
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._-]{16,}`),
	// A PEM private key, pasted where a path to one goes.
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
}

// looksLikeCredential reports whether s matches a known credential shape.
func looksLikeCredential(s string) bool {
	for _, re := range credentialPatterns {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// runChecks performs the semantic validation that cannot be done purely
// while decoding one layer: it needs the fully merged value (credential
// scan, loopback check) or an outside fact (the agent's APIStyle, for the
// routing capability check). Called by both Load and Override so a Fatal
// Issue is caught the moment it becomes true, not only when a caller
// remembers to invoke Check.
func runChecks(e *Effective) {
	// Rebuilt, not appended to: Override calls runChecks a second time on
	// the same *Effective, and every derived check would otherwise report
	// its finding once per call.
	e.checkIssues = nil
	applyOrg(e)
	scanCredentials(e)
	checkUpstream(e)
	checkRoutingCapability(e)
	checkRoutes(e)
	checkBackendCredentials(e)
	checkBackendKeys(e)
	checkBackendTLS(e)
	checkChatGPTRouting(e)
	checkNative(e)
	checkModels(e)
	checkSandboxEnv(e)
}

// checkNative rejects a native.backend nothing declares, which would otherwise only
// come to light in the log of a session that can't run.
func checkNative(e *Effective) {
	checkInflightNames(e)
	name := e.NativeBackend.V
	if name == "" {
		return
	}
	if _, ok := e.Backends.V[name]; ok {
		return
	}
	// What a client chose can't stop a launch: nothing a client wrote may, and the
	// gateway it named can go with no one having done anything wrong.
	level := LevelError
	if strings.HasSuffix(filepath.ToSlash(e.NativeBackend.Source), AppConfigName) {
		level = LevelWarning
	}
	e.checkIssues = append(e.checkIssues, Issue{
		Path:    "native.backend",
		Message: fmt.Sprintf("native.backend names %q, which no [backends] table declares%s", name, didYouMeanBackend(name, e.Backends.V)),
		Source:  e.NativeBackend.Source,
		Level:   level,
	})
}

// checkInflightNames warns of a limit for an account nothing is called, which would
// otherwise just never apply.
func checkInflightNames(e *Effective) {
	for _, name := range slices.Sorted(maps.Keys(e.NativeProviderMaxInflight.V)) {
		if _, ok := e.Backends.V[name]; ok || validAPIStyle(name) {
			continue
		}
		e.checkIssues = append(e.checkIssues, Issue{
			Path:    "native.provider_max_inflight." + name,
			Message: fmt.Sprintf("%q is neither a provider (\"anthropic\", \"openai\" or \"anthropic-vertex\") nor a [backends] name%s", name, didYouMeanBackend(name, e.Backends.V)),
			Source:  e.NativeProviderMaxInflight.Source,
			Level:   LevelWarning,
		})
	}
}

// checkUpstream holds upstream to the rules of a backend's base_url. It
// receives the agent's own credential, which is no less worth protecting.
func checkUpstream(e *Effective) {
	if e.Upstream.V == "" {
		return
	}
	if is := validateBaseURL("upstream", e.Upstream.V, e.Upstream.Source); is != nil {
		e.checkIssues = append(e.checkIssues, *is)
	}
}

// checkChatGPTRouting rejects chatgpt_routing on any agent but Codex. A
// setting that names one agent's login and quietly does nothing on another
// would leave the user believing traffic is being captured when it is not.
func checkChatGPTRouting(e *Effective) {
	if !e.ChatGPTRouting.V {
		return
	}
	if e.Agent != "codex" {
		e.checkIssues = append(e.checkIssues, Issue{
			Path: "chatgpt_routing",
			Message: fmt.Sprintf("chatgpt_routing applies only to codex, not %q — "+
				"move it to [agents.codex]", e.Agent),
			Source: e.ChatGPTRouting.Source,
			Level:  LevelError,
		})
		return
	}
	if msg := e.ChatGPTUpstreamWarning(); msg != "" {
		e.checkIssues = append(e.checkIssues, Issue{
			Path:    "upstream",
			Message: msg,
			Source:  e.Upstream.Source,
			Level:   LevelWarning,
		})
	}
}

// ChatGPTUpstreamWarning says where a ChatGPT login will really go when
// upstream names a host other than the ChatGPT backend's. The override stays
// allowed, since it is the way out if that backend moves, but an upstream set
// for API-key use would otherwise start receiving the login without a word
// the moment chatgpt_routing is turned on. Empty when there is nothing to say.
func (e *Effective) ChatGPTUpstreamWarning() string {
	if e.Upstream.V == "" || sameHost(e.Upstream.V, CodexChatGPTUpstream) {
		return ""
	}
	return fmt.Sprintf("chatgpt_routing sends the ChatGPT token and account id to %s, "+
		"because upstream names it instead of %s", e.Upstream.V, CodexChatGPTUpstream)
}

// scanCredentials rejects any string value in the merged config that looks
// like a credential, wherever it appears. This is Fatal — the one Fatal
// category — because Load and Override both refuse to hand back a
// configuration in this state, per internal-docs/08-configuration.md's
// "No credentials in config. Ever."
func scanCredentials(e *Effective) {
	check := func(path, source, val string) {
		if val != "" && looksLikeCredential(val) {
			e.checkIssues = append(e.checkIssues, Issue{
				Path: path,
				Message: "value looks like a credential (API key or bearer token) — " +
					"never put credentials in config; they come from the environment " +
					"or the agent's own auth",
				Source: source,
				Level:  LevelFatal,
			})
		}
	}
	check("binary", e.Binary.Source, e.Binary.V)
	check("upstream", e.Upstream.Source, e.Upstream.V)
	check("native.model", e.NativeModel.Source, e.NativeModel.V)
	check("native.subagent_model", e.NativeSubagentModel.Source, e.NativeSubagentModel.V)
	for pattern, r := range e.Models {
		// The Path can't name the table: here the name is what mustn't be repeated.
		check("models", r.source(), pattern)
	}
	for i, r := range e.Routes.V {
		path := fmt.Sprintf("route[%d]", i)
		check(path+".match", r.Source, r.Match)
		check(path+".model", r.Source, r.Model)
	}
	for k, v := range e.Env.V {
		check("env."+k, e.Env.Source, k)
		check("env."+k, e.Env.Source, v)
	}
	// The Path can't name what these hold, for the reason it can't above.
	for _, name := range e.SandboxInherit.V {
		check("sandbox.env.inherit", e.SandboxInherit.Source, name)
	}
	for _, pattern := range e.SandboxExclude.V {
		check("sandbox.env.exclude", e.SandboxExclude.Source, pattern)
	}
	for name, v := range e.SandboxSet {
		check("sandbox.env.set", v.Source, name)
		check("sandbox.env.set", v.Source, v.V)
	}
	for name, b := range e.Backends.V {
		check("backends."+name+".base_url", b.Source, b.BaseURL)
		// api_key_env holds a variable *name*, so a credential-shaped value
		// here means someone pasted the key itself into the wrong field —
		// exactly the mistake worth catching loudly.
		check("backends."+name+".api_key_env", b.Source, b.APIKeyEnv)
		for _, arg := range b.APIKeyHelper.V {
			check("backends."+name+".api_key_helper", b.APIKeyHelper.Source, arg)
		}
		for hk, hv := range b.Headers {
			check("backends."+name+".headers."+hk, b.Source, hv)
		}
		check("backends."+name+".ca_file", b.CAFile.Source, b.CAFile.V)
		check("backends."+name+".client_cert_file", b.ClientCertFile.Source, b.ClientCertFile.V)
		check("backends."+name+".client_key_file", b.ClientKeyFile.Source, b.ClientKeyFile.V)
	}
}

// checkRoutes resolves the rule list against the declared backends and
// records whatever will not resolve: an undeclared backend, a backend whose
// wire format the agent does not speak, or a rule an earlier rule shadows.
// Routing is decided before the child launches, so these surface now rather
// than as a failed request twenty minutes into a session.
func checkRoutes(e *Effective) {
	if len(e.Routes.V) == 0 {
		return
	}
	style := e.agentDefaults.APIStyle
	_, issues := e.Resolve(style)
	e.checkIssues = append(e.checkIssues, issues...)
}

// checkBackendCredentials rejects a remote backend that names no
// api_key_env and is not the agent's own upstream. Such a backend would be
// sent requests with the agent's credential stripped and nothing put in its
// place — a guaranteed 401, and a config the user plainly did not mean.
// A loopback backend is exempt: a local inference server wanting no auth is
// the normal case.
func checkBackendCredentials(e *Effective) {
	upstream := e.agentDefaults.Upstream
	if e.Upstream.V != "" {
		upstream = e.Upstream.V
	}
	for _, name := range sortedBackendNames(e.Backends.V) {
		b := e.Backends.V[name]
		if b.APIKeyEnv != "" || b.APIKeyHelper.Source != "" || b.HasClientCert() || b.Policy(upstream) != AuthNone {
			continue
		}
		if u, err := url.Parse(b.BaseURL); err == nil && isLoopbackAddr(u.Host) {
			continue
		}
		e.checkIssues = append(e.checkIssues, Issue{
			Path: "backends." + name + ".api_key_env",
			Message: fmt.Sprintf(
				"backend %q is remote and names no api_key_env — omni strips the agent's "+
					"credential before forwarding, so requests would arrive unauthenticated",
				name,
			),
			Source: b.Source,
			Level:  LevelError,
		})
	}
}

// checkBackendKeys warns about a declared backend whose api_key_env resolves
// to nothing — neither in the environment nor in the credentials file. A
// warning, not an error: a backend can be declared and unused, and only a
// route that actually targets it needs the credential. cmd/omni promotes
// this to a hard failure when such a route exists — see resolveRouter.
func checkBackendKeys(e *Effective) {
	for _, name := range sortedBackendNames(e.Backends.V) {
		b := e.Backends.V[name]
		if b.APIKeyEnv == "" {
			continue
		}
		if _, _, ok := e.BackendSecret(b); ok {
			continue
		}
		e.checkIssues = append(e.checkIssues, Issue{
			Path: "backends." + name + ".api_key_env",
			Message: fmt.Sprintf(
				"$%s is set neither in the environment nor in %s; routes to backend %q will fail",
				b.APIKeyEnv, e.CredentialsPathForMessage(), name,
			),
			Source: b.Source,
			Level:  LevelWarning,
		})
	}
}

// checkBackendTLS reads each backend's certificate files as a request would, and says
// now what would stop one: a file that can't be read, a key outside omni's home or
// that others can read, or a CA bundle with no CA in it. It also says that a route
// to such a backend goes without them, as a launch's proxy doesn't use them.
func checkBackendTLS(e *Effective) {
	for _, name := range sortedBackendNames(e.Backends.V) {
		b := e.Backends.V[name]
		files := b.TLSFiles(e.home)
		if !files.Set() {
			continue
		}
		if _, err := clientcert.Config(files); err != nil {
			e.checkIssues = append(e.checkIssues, Issue{
				Path:    "backends." + name,
				Message: fmt.Sprintf("backend %q can't use its certificates: %v", name, err),
				Source:  b.Source,
				Level:   LevelError,
			})
		}
	}
	for i, r := range e.Routes.V {
		b, ok := e.Backends.V[r.Backend]
		if !ok || !b.TLSFiles(e.home).Set() {
			continue
		}
		e.checkIssues = append(e.checkIssues, Issue{
			Path: fmt.Sprintf("route[%d]", i),
			Message: fmt.Sprintf("backend %q has ca_file or a client certificate, which only omni's own sessions use: "+
				"an agent routed there goes without them, so use the system's trusted certificates for it instead", r.Backend),
			Source: r.Source,
			Level:  LevelWarning,
		})
	}
}

// isLoopbackAddr reports whether addr (a "host:port", bare host, or bare IP)
// names loopback. Anything it cannot positively identify as loopback is
// treated as not loopback — the safe default for a security check.
func isLoopbackAddr(addr string) bool {
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	// ASCII only: EqualFold would take U+017F for s.
	if strings.ToLower(host) == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkRoutingCapability errors (LevelError, not Fatal — this does not
// stop Load, matching the doc's placement of this rule under `config
// check`'s semantic validation rather than under §Security's "reject at
// load" items) when routing rules are set for an agent whose wire style
// cannot be rewritten.
func checkRoutingCapability(e *Effective) {
	if len(e.Routes.V) == 0 {
		return
	}
	style := e.agentDefaults.APIStyle
	if style == "" || validAPIStyle(style) {
		return
	}
	e.checkIssues = append(e.checkIssues, Issue{
		Path: "route",
		Message: fmt.Sprintf(
			"cannot apply routing rules for agent %q: omni does not decode its API style (%s), so the rules cannot be honored and the launch is refused",
			e.Agent, style,
		),
		Source: e.Routes.Source,
		Level:  LevelError,
	})
}

// Check returns every validation problem found for this configuration:
// unknown keys (with near-miss suggestions), disallowed project-config
// keys, unparsable durations and enums — all collected while Load merged
// each layer — plus the checks above. This is what `omni config check`
// prints; a nonzero exit corresponds to any Issue at LevelError.
func (e *Effective) Check() []Issue {
	return e.allIssues()
}
