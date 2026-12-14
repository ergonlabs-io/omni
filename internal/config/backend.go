package config

import (
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/clientcert"
	"github.com/ergonlabs-io/omni/internal/glob"
	"github.com/ergonlabs-io/omni/internal/suggest"
)

// backendNameRe constrains backend names to a boring, shell-safe charset.
// The name appears in config keys, in rules, and in error messages; keeping
// it narrow means it never needs quoting or escaping.
var backendNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// Backend is one declared destination a routing rule can target: a base
// URL, optionally the environment variable holding its credential, the wire
// format it speaks, and the model to ask it for.
//
// Backends are global (~/.omni/omni.conf); rules are per-agent. An endpoint
// is an endpoint, but "claude-opus-5" is meaningless to Codex.
//
// A project-local .omni.conf can never declare a backend. Declaring one is
// declaring somewhere your prompts may be sent, which is not a decision a
// repository you cloned gets to make for you.
type Backend struct {
	// Name is the key under [backends.<name>].
	Name string
	// BaseURL is the scheme://host[/path] requests are forwarded to. The
	// agent's request path is appended, so an Anthropic-native backend
	// serving /v1/messages is declared as the part before /v1.
	BaseURL string
	// APIKeyEnv names the environment variable holding this backend's
	// credential. At launch omni looks it up in its own environment and,
	// failing that, in ~/.omni/credentials — never in config, which is what
	// makes this a variable *name* rather than a key. Empty is legal only
	// for a loopback endpoint (a local model server wanting no auth) or for
	// a backend that is the agent's own upstream — see AuthPolicy.
	APIKeyEnv string
	// APIStyle is the wire format this backend speaks. It must match the
	// agent's own style: omni routes, it does not translate.
	APIStyle string
	// Model is what to actually ask this backend for, when a rule targeting
	// it does not name a model of its own.
	Model string
	// Headers are extra headers set on every request to this backend, for
	// endpoints that want attribution (OpenRouter's HTTP-Referer, X-Title).
	Headers map[string]string
	// Source is the file:line that declared this backend.
	Source string

	// MaxAttempts and RetryBudget replace a native session's retry limits, and
	// StreamIdleTimeout how long its requests wait on a silent stream. An empty
	// Source means the backend doesn't set the key. These three are the only keys
	// of a backend that -c can change.
	MaxAttempts       Value[int]
	RetryBudget       Value[time.Duration]
	StreamIdleTimeout Value[time.Duration]
	// APIKeyHelper is a program and its arguments, which print a short-lived key. It
	// is an alternative to APIKeyEnv, native sessions only, and read from omni.conf
	// and nowhere else: the daemon runs it as the person running the daemon, outside
	// any sandbox. See internal/keyhelper.
	APIKeyHelper Value[[]string]
	// AuthScheme says how a native session sends the key to an Anthropic-style
	// backend: x-api-key, which is what empty means, or bearer. OpenAI-style backends
	// always take a bearer token, and a launch's proxy always sends one.
	AuthScheme string
	// Gateway says this backend came from the gateways file, rather than from a file
	// a person wrote. Offered is what it can offer beyond Model: what a person typed
	// and what the gateway listed.
	Gateway bool
	Offered []string
	// Sees says, for a gateway, which models its list says can be shown pictures and
	// which can't. A model it says nothing about isn't in it.
	Sees map[string]bool
	// Models are the [backends.<name>.models.<glob>] tables: a model's own API style
	// where it isn't the backend's. Read them through StyleFor.
	Models map[string]ModelStyle
	// VertexProject and VertexLocation say where Claude on Vertex AI is called, for a
	// backend whose api_style is anthropic-vertex and for no other. The location is
	// global when the backend sets none. See VertexLocationOf.
	VertexProject  Value[string]
	VertexLocation Value[string]

	// CAFile, ClientCertFile and ClientKeyFile are this backend's own TLS trust and
	// identity, as absolute paths: a PEM CA bundle that adds to the system's roots for
	// this backend alone, and a client certificate with its key, which has to be in
	// omni's home. Native sessions only: a launch's proxy doesn't use them. Read them
	// through TLSFiles. See internal/clientcert.
	CAFile         Value[string]
	ClientCertFile Value[string]
	ClientKeyFile  Value[string]
}

// TLSFiles is what internal/clientcert reads for this backend. home is omni's, where
// a client key has to be.
func (b Backend) TLSFiles(home string) clientcert.Files {
	return clientcert.Files{CA: b.CAFile.V, Cert: b.ClientCertFile.V, Key: b.ClientKeyFile.V, KeyRoot: home}
}

// HasClientCert reports whether this backend presents a client certificate, which is
// a credential like a key.
func (b Backend) HasClientCert() bool { return b.ClientCertFile.V != "" || b.ClientKeyFile.V != "" }

// ModelStyle is one [backends.<name>.models.<glob>] table.
type ModelStyle struct {
	APIStyle Value[string]
}

// StyleFor says which API style a model speaks on this backend, and where that was
// set. The most specific glob that matches wins, as for [models.<glob>], and a model
// none matches speaks the backend's default. It reads config only: what a model or a
// response says never picks the adapter.
func (b Backend) StyleFor(model string) (style, source string) {
	for _, pattern := range slices.SortedFunc(maps.Keys(b.Models), moreSpecific) {
		if glob.Match(pattern, model) {
			return b.Models[pattern].APIStyle.V, b.Models[pattern].APIStyle.Source
		}
	}
	return b.APIStyle, b.Source
}

// rawBackendModel mirrors a [backends.<name>.models.<glob>] table.
type rawBackendModel struct {
	APIStyle *string `toml:"api_style"`
}

// rawBackend mirrors a [backends.<name>] table.
type rawBackend struct {
	BaseURL   *string           `toml:"base_url"`
	APIKeyEnv *string           `toml:"api_key_env"`
	APIStyle  *string           `toml:"api_style"`
	Model     *string           `toml:"model"`
	Headers   map[string]string `toml:"headers"`

	MaxAttempts       *int     `toml:"max_attempts"`
	RetryBudget       *string  `toml:"retry_budget"`
	StreamIdleTimeout *string  `toml:"stream_idle_timeout"`
	APIKeyHelper      []string `toml:"api_key_helper"`
	AuthScheme        *string  `toml:"auth_scheme"`
	VertexProject     *string  `toml:"vertex_project"`
	VertexLocation    *string  `toml:"vertex_location"`
	CAFile            *string  `toml:"ca_file"`
	ClientCertFile    *string  `toml:"client_cert_file"`
	ClientKeyFile     *string  `toml:"client_key_file"`

	Models map[string]rawBackendModel `toml:"models"`
}

// knownBackendPaths are the recognized dotted keys inside a
// [backends.<name>] table. headers is a wildcard: its right-hand sides are
// user-chosen header names, not schema.
var knownBackendPaths = map[string]bool{
	"base_url":            true,
	"api_key_env":         true,
	"api_style":           true,
	"model":               true,
	"max_attempts":        true,
	"retry_budget":        true,
	"stream_idle_timeout": true,
	"api_key_helper":      true,
	"auth_scheme":         true,
	"vertex_project":      true,
	"vertex_location":     true,
	"ca_file":             true,
	"client_cert_file":    true,
	"client_key_file":     true,
}

var knownBackendWildcards = []string{"headers"}

// AuthPolicy says what omni does with the agent's own inbound credential
// when forwarding to a backend.
type AuthPolicy int

const (
	// AuthSubstitute strips the agent's credential and sends the backend's
	// own, from APIKeyEnv. The normal case for a third party.
	AuthSubstitute AuthPolicy = iota
	// AuthPreserve forwards the request's credentials untouched. Only ever
	// chosen when the backend resolves to the same host the agent would
	// have reached anyway, which makes "stripping" meaningless — this is
	// what lets [backends.anthropic] be declared and targeted explicitly.
	AuthPreserve
	// AuthNone strips the agent's credential and sends none at all: a local
	// inference server that wants no authentication.
	AuthNone
)

// Policy decides how to treat the agent's credential when forwarding to b.
// agentUpstream is the agent profile's default upstream URL.
//
// The rule is host-based rather than name-based on purpose. Whether a
// credential may travel is a question about *where the bytes are going*,
// and a config that named a backend "anthropic" and pointed it elsewhere
// must not be able to talk omni into leaking a token there.
func (b Backend) Policy(agentUpstream string) AuthPolicy {
	if b.APIKeyEnv != "" {
		return AuthSubstitute
	}
	if sameHost(b.BaseURL, agentUpstream) {
		return AuthPreserve
	}
	return AuthNone
}

// sameHost reports whether two URLs address the same host and port.
func sameHost(a, b string) bool {
	ua, err := url.Parse(a)
	if err != nil {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil {
		return false
	}
	return ua.Host != "" && ua.Host == ub.Host
}

// applyBackends overlays the [backends] table onto e. Unlike the scalar
// settings this is a whole-table merge by backend name: two layers may each
// declare different backends, but a later layer redeclaring a name replaces
// it entirely rather than merging field by field. A half-overridden backend
// (this layer's base_url, that layer's api_key_env) is a configuration
// nobody can reason about.
func applyBackends(e *Effective, raw map[string]rawBackend, loc locator, issues *[]Issue) {
	if len(raw) == 0 {
		return
	}
	merged := make(map[string]Backend, len(e.Backends.V)+len(raw))
	for k, v := range e.Backends.V {
		merged[k] = v
	}
	for name, rb := range raw {
		path := "backends." + name
		source := loc(path)

		if !backendNameRe.MatchString(name) {
			*issues = append(*issues, Issue{
				Path:    path,
				Message: fmt.Sprintf("invalid backend name %q (want lowercase letters, digits, '-' or '_')", name),
				Source:  source,
				Level:   LevelError,
			})
			continue
		}

		b := Backend{Name: name, Source: source, Headers: rb.Headers}

		// The style comes first: a Vertex backend's address follows from its location,
		// so its base_url is optional.
		b.APIStyle = APIStyleAnthropic
		if rb.APIStyle != nil {
			b.APIStyle = *rb.APIStyle
		}
		if !validAPIStyle(b.APIStyle) {
			*issues = append(*issues, Issue{
				Path:    path + ".api_style",
				Message: invalidAPIStyle(b.APIStyle),
				Source:  source,
				Level:   LevelError,
			})
			continue
		}

		vertex := b.APIStyle == APIStyleAnthropicVertex
		if rb.BaseURL == nil || *rb.BaseURL == "" {
			if !vertex {
				*issues = append(*issues, Issue{
					Path:    path + ".base_url",
					Message: fmt.Sprintf("backend %q has no base_url", name),
					Source:  source,
					Level:   LevelError,
				})
				continue
			}
		} else {
			b.BaseURL = strings.TrimRight(*rb.BaseURL, "/")
			if iss := validateBaseURL(path+".base_url", b.BaseURL, source); iss != nil {
				*issues = append(*issues, *iss)
				continue
			}
			if iss := checkBaseURLPath(path+".base_url", b.BaseURL, source); iss != nil {
				*issues = append(*issues, *iss)
			}
		}

		if rb.APIKeyEnv != nil {
			b.APIKeyEnv = *rb.APIKeyEnv
		}
		if rb.Model != nil {
			b.Model = *rb.Model
		}
		if !applyVertex(&b, rb, path, loc, issues) {
			continue
		}

		if rb.AuthScheme != nil {
			b.AuthScheme = *rb.AuthScheme
		}
		if !ValidAuthScheme(b.AuthScheme) {
			*issues = append(*issues, Issue{
				Path:    path + ".auth_scheme",
				Message: fmt.Sprintf("invalid auth_scheme %q (want %q or %q)", b.AuthScheme, AuthSchemeAPIKey, AuthSchemeBearer),
				Source:  source,
				Level:   LevelError,
			})
			continue
		}

		if !applyBackendModels(&b, rb.Models, path, loc, issues) || !checkVertexModels(&b, path, loc, issues) {
			continue
		}
		if !applyHelper(&b, rb.APIKeyHelper, path+".api_key_helper", loc, issues) {
			continue
		}
		if !applyTLS(&b, rb, path, loc, issues) {
			continue
		}
		applyBackendLimits(&b, rb, path, loc, issues)

		merged[name] = b
	}
	e.Backends = Value[map[string]Backend]{merged, loc("backends")}
}

// applyBackendModels reads a backend's per-model API styles. A bad one drops the
// backend: with it ignored, a model would be sent to an API that doesn't speak its
// format, and the person would meet that as a gateway's error.
func applyBackendModels(b *Backend, raw map[string]rawBackendModel, path string, loc locator, issues *[]Issue) bool {
	ok := true
	for _, pattern := range slices.Sorted(maps.Keys(raw)) {
		base := path + ".models." + pattern
		bad := func(key, message string) {
			*issues = append(*issues, Issue{Path: base + key, Message: message, Source: loc(base + key), Level: LevelError})
			ok = false
		}
		if !ValidModelGlob(pattern) {
			bad("", fmt.Sprintf("%q can't be a model's name or pattern", pattern))
			continue
		}
		style := raw[pattern].APIStyle
		if style == nil {
			bad("", fmt.Sprintf("backend %q sets nothing for %q: the table needs api_style", b.Name, pattern))
			continue
		}
		if !validAPIStyle(*style) {
			bad(".api_style", invalidAPIStyle(*style))
			continue
		}
		if b.Models == nil {
			b.Models = map[string]ModelStyle{}
		}
		b.Models[pattern] = ModelStyle{APIStyle: Value[string]{*style, loc(base + ".api_style")}}
	}
	return ok
}

// applyHelper validates a backend's api_key_helper. A backend with a helper that
// can't be used is dropped rather than left to run with no key.
func applyHelper(b *Backend, command []string, path string, loc locator, issues *[]Issue) bool {
	if command == nil {
		return true
	}
	refuse := func(message string) bool {
		*issues = append(*issues, Issue{Path: path, Message: message, Source: loc(path), Level: LevelError})
		return false
	}
	if b.APIKeyEnv != "" {
		return refuse(fmt.Sprintf("backend %q names both api_key_env and api_key_helper, and a key comes from one place", b.Name))
	}
	if len(command) == 0 || !filepath.IsAbs(command[0]) {
		return refuse("api_key_helper starts with the program's absolute path: the daemon's PATH and folder aren't your shell's")
	}
	b.APIKeyHelper = Value[[]string]{command, loc(path)}
	return true
}

// applyTLS reads a backend's certificate files. A bad one drops the backend: without
// its CA it would fail on every call, and without its certificate a gateway that asks
// for one refuses it, and either way the person would meet that as something else.
// What the files hold is read when a request needs them, so a rotated file counts.
func applyTLS(b *Backend, r rawBackend, path string, loc locator, issues *[]Issue) bool {
	ok := true
	set := func(raw *string, key string, v *Value[string]) {
		if raw == nil {
			return
		}
		if !filepath.IsAbs(*raw) {
			*issues = append(*issues, Issue{Path: path + "." + key, Message: fmt.Sprintf("%s is an absolute path: the daemon's folder isn't your shell's", key), Source: loc(path + "." + key), Level: LevelError})
			ok = false
			return
		}
		*v = Value[string]{filepath.Clean(*raw), loc(path + "." + key)}
	}
	set(r.CAFile, "ca_file", &b.CAFile)
	set(r.ClientCertFile, "client_cert_file", &b.ClientCertFile)
	set(r.ClientKeyFile, "client_key_file", &b.ClientKeyFile)
	if ok && (b.ClientCertFile.V == "") != (b.ClientKeyFile.V == "") {
		*issues = append(*issues, Issue{
			Path:    path + ".client_cert_file",
			Message: fmt.Sprintf("backend %q names one of client_cert_file and client_key_file: a client certificate needs both", b.Name),
			Source:  loc(path),
			Level:   LevelError,
		})
		ok = false
	}
	return ok
}

// applyBackendLimits overlays what r sets of a backend's limits. A bad value leaves
// whatever was there.
func applyBackendLimits(b *Backend, r rawBackend, path string, loc locator, issues *[]Issue) {
	if r.MaxAttempts != nil && atLeast(*r.MaxAttempts, 1, path+".max_attempts", loc, issues) {
		b.MaxAttempts = Value[int]{*r.MaxAttempts, loc(path + ".max_attempts")}
	}
	if d, ok := durationOK(r.RetryBudget, path+".retry_budget", loc, issues); ok {
		b.RetryBudget = Value[time.Duration]{d, loc(path + ".retry_budget")}
	}
	if d, ok := durationOK(r.StreamIdleTimeout, path+".stream_idle_timeout", loc, issues); ok {
		b.StreamIdleTimeout = Value[time.Duration]{d, loc(path + ".stream_idle_timeout")}
	}
}

// durationOK reads a duration a person set, such as "90s". Under a second would stop
// every request.
func durationOK(raw *string, path string, loc locator, issues *[]Issue) (time.Duration, bool) {
	if raw == nil {
		return 0, false
	}
	d, err := time.ParseDuration(*raw)
	if err == nil && d >= time.Second {
		return d, true
	}
	*issues = append(*issues, Issue{
		Path:    path,
		Message: fmt.Sprintf("invalid duration %q (want one of a second or more, such as \"90s\" or \"5m\")", *raw),
		Source:  loc(path),
		Level:   LevelError,
	})
	return 0, false
}

// applyBackendOverrides is -c's way in to a backend, a key at a time. It can't declare
// one: where prompts go is omni.conf's to say.
func applyBackendOverrides(e *Effective, patches map[string]rawBackend, loc locator) error {
	if len(patches) == 0 {
		return nil
	}
	merged := maps.Clone(e.Backends.V)
	for _, name := range slices.Sorted(maps.Keys(patches)) {
		b, ok := merged[name]
		if !ok {
			return fmt.Errorf("no [backends.%s] in omni.conf%s", name, didYouMeanBackend(name, e.Backends.V))
		}
		applyBackendLimits(&b, patches[name], "backends."+name, loc, &e.Issues)
		merged[name] = b
	}
	e.Backends.V = merged
	return nil
}

// modelGlobRe is what a per-model table may be named: a model's name, with * and ?.
var modelGlobRe = regexp.MustCompile(`^[A-Za-z0-9*?][A-Za-z0-9._:/@+*?-]{0,127}$`)

// ValidModelGlob reports whether s can name a model or a pattern of them.
func ValidModelGlob(s string) bool { return modelGlobRe.MatchString(s) && !looksLikeCredential(s) }

// The api_style values: each names a wire format, which is what a backend speaks,
// not who made the models behind it. A format omni comes to speak gets a value of its
// own, and these keep their meaning: see plannedAPIStyles.
const (
	// APIStyleAnthropic is Anthropic's Messages API, /v1/messages.
	APIStyleAnthropic = "anthropic"
	// APIStyleOpenAI is OpenAI's Responses API, /v1/responses. It is not Chat
	// Completions, which most "OpenAI-compatible" servers speak.
	APIStyleOpenAI = "openai"
	// APIStyleAnthropicVertex is Claude on Google Vertex AI: the Messages API, reached
	// at a project and a location, and signed in with a token from api_key_helper.
	APIStyleAnthropicVertex = "anthropic-vertex"
)

// plannedAPIStyles are the values kept for wire formats omni doesn't speak yet, and
// what each is, so a config that names one is told so rather than that it's a typo.
var plannedAPIStyles = map[string]string{
	"chat-completions": "OpenAI's Chat Completions, which most OpenAI-compatible servers speak",
	"bedrock":          "Amazon Bedrock's Converse API",
}

// apiStyleWords says which styles a backend can have, for an error.
const apiStyleWords = `"anthropic" (Anthropic Messages), "openai" (OpenAI Responses) or "anthropic-vertex" (Claude on Vertex AI)`

func validAPIStyle(s string) bool {
	return s == APIStyleAnthropic || s == APIStyleOpenAI || s == APIStyleAnthropicVertex
}

// invalidAPIStyle says why s can't be an api_style.
func invalidAPIStyle(s string) string {
	if what, ok := plannedAPIStyles[strings.ReplaceAll(strings.ToLower(s), "_", "-")]; ok {
		return fmt.Sprintf("api_style %q isn't supported yet: omni doesn't speak %s. It speaks %s", s, what, apiStyleWords)
	}
	return fmt.Sprintf("invalid api_style %q (want %s)", s, apiStyleWords)
}

// validateBaseURL rejects a URL omni cannot safely forward to: a backend's
// base_url, or the agent's upstream. Plaintext http is allowed only for
// loopback: every request to one carries a live credential in its headers, and
// sending that in the clear to anywhere but this machine is a credential leak,
// not a preference.
func validateBaseURL(path, raw, source string) *Issue {
	key := path[strings.LastIndexByte(path, '.')+1:]
	u, err := url.Parse(raw)
	if err != nil {
		return &Issue{
			Path:    path,
			Message: fmt.Sprintf("invalid %s %q: %s", key, raw, err),
			Source:  source,
			Level:   LevelError,
		}
	}
	if u.Host == "" {
		return &Issue{
			Path:    path,
			Message: fmt.Sprintf("%s %q has no host", key, raw),
			Source:  source,
			Level:   LevelError,
		}
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackAddr(u.Host) {
			return nil
		}
		return &Issue{
			Path: path,
			Message: fmt.Sprintf(
				"%s %q is plaintext http to a non-loopback host — omni may send a live "+
					"credential on every request and will not transmit it unencrypted",
				key, raw,
			),
			Source: source,
			Level:  LevelFatal,
		}
	default:
		return &Issue{
			Path:    path,
			Message: fmt.Sprintf("%s %q must be https (or http on loopback), got scheme %q", key, raw, u.Scheme),
			Source:  source,
			Level:   LevelError,
		}
	}
}

// agentRequestSuffixes are the path tails a base_url must not already end
// with, longest first so the reported fix strips the whole thing. Anthropic
// agents request /v1/messages, OpenAI-style ones /v1/chat/completions; both
// share the /v1 that makes the bare version worth catching too.
var agentRequestSuffixes = []string{
	"/v1/messages/count_tokens",
	"/v1/chat/completions",
	"/v1/messages",
	"/v1",
}

// checkBaseURLPath catches a base_url that already contains the path the
// agent is going to send.
//
// omni forwards by joining the agent's own request path onto base_url
// (proxy.Server's Rewrite calls httputil.ProxyRequest.SetURL, which joins
// rather than replaces). So the backend written the way every provider
// documents its own base URL — "https://openrouter.ai/api/v1", which is
// therefore what people paste — makes omni request /api/v1/v1/messages.
//
// Backends answer that with a 404, and the 404 is usually an HTML page from
// the provider's *website* rather than a JSON error from its API, so the
// agent renders it as something unrelated to the URL: Claude Code reports it
// as "the selected model may not exist". Nothing in that message points at
// base_url, which makes this expensive to diagnose from the agent's side —
// and it is entirely predictable from the config alone, which is what earns
// it a check. Before this, `config check` called such a config "ok".
//
// It is a Warning, not an Error: omni does not rewrite a URL the user wrote,
// and a backend genuinely serving /v1/v1/messages is absurd rather than
// impossible. Naming the problem and the fix is the whole job; silently
// correcting the URL would be the worse habit.
func checkBaseURLPath(path, raw, source string) *Issue {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil // validateBaseURL already reported this
	}
	trimmed := strings.TrimRight(u.Path, "/")
	if trimmed == "" {
		return nil
	}
	for _, suffix := range agentRequestSuffixes {
		if !strings.HasSuffix(trimmed, suffix) {
			continue
		}
		// Show the URL the agent's own request would actually produce, and
		// the base_url that fixes it. A message that only says "looks wrong"
		// leaves the reader to work out the join rule for themselves.
		broken := fmt.Sprintf("%s://%s%s/v1/messages", u.Scheme, u.Host, trimmed)
		fixed := strings.TrimSuffix(raw, "/")
		fixed = strings.TrimSuffix(fixed, suffix)
		return &Issue{
			Path: path,
			Message: fmt.Sprintf(
				"base_url %q already ends in %s, but omni appends the agent's own "+
					"request path — requests would go to %s, which backends answer "+
					"with 404. Drop it: base_url = %q",
				raw, suffix, broken, fixed,
			),
			Source: source,
			Level:  LevelWarning,
		}
	}
	return nil
}

func didYouMeanBackend(got string, declared map[string]Backend) string {
	near := suggest.Near(got, sortedBackendNames(declared))
	if len(near) == 0 {
		return ""
	}
	return " (did you mean: " + strings.Join(near, ", ") + "?)"
}

func sortedBackendNames(m map[string]Backend) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
