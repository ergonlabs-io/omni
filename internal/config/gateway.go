package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// GatewaysConfigName is where gateways a person set up through a client are kept,
// under the omni home. It is apart from the app layer because that file's rule is
// that it can't say where a prompt goes, and this file does nothing else. Nothing
// but gateway.save and gateway.remove writes it. It sits under omni.conf, so a
// backend a person declared by the same name replaces one here.
const GatewaysConfigName = "settings.d/gateways.toml"

// gatewaysPerm is the mode the file is written with. It says where prompts go and
// which program prints a key, so a file others can change is ignored.
const gatewaysPerm fs.FileMode = 0o600

// Limits on what a client can have stored.
const (
	maxGatewayName    = 64
	maxGatewayHeaders = 32
	maxGatewayModels  = 500
	maxGatewayKey     = 16 << 10
)

// Auth schemes, which say how a key is sent to an Anthropic-style API. An
// OpenAI-style one is always sent a bearer token.
const (
	AuthSchemeAPIKey = "x-api-key"
	AuthSchemeBearer = "bearer"
)

// Gateway is one gateway as the file holds it: a backend, with the models it was
// seen to have. A key is never here: APIKeyEnv only names one in ~/.omni/credentials.
type Gateway struct {
	BaseURL      string            `toml:"base_url"`
	APIStyle     string            `toml:"api_style"`
	AuthScheme   string            `toml:"auth_scheme,omitempty"`
	APIKeyEnv    string            `toml:"api_key_env,omitempty"`
	APIKeyHelper []string          `toml:"api_key_helper,omitempty"`
	Headers      map[string]string `toml:"headers,omitempty"`
	Model        string            `toml:"model,omitempty"`
	// These two are lists of names, and not `models`, which is a table of a
	// backend's per-model API styles.
	Models []string `toml:"typed_models,omitempty"`  // typed by a person
	Listed []string `toml:"listed_models,omitempty"` // what the gateway last listed
	// ListedAt is when it listed them. A list older than this field has none.
	ListedAt time.Time `toml:"listed_at,omitempty"`
	// Prices are what that list said its models cost, so a call is priced after a
	// restart too. Only OpenRouter's list says.
	Prices map[string]ListedPrice `toml:"listed_prices,omitempty"`
	// The listed models that the list said can be shown pictures, and those it said
	// can't. One in neither it said nothing about.
	ImageModels []string `toml:"listed_image_models,omitempty"`
	TextModels  []string `toml:"listed_text_models,omitempty"`
	// CA and ClientCert say the gateway has its own CA bundle, and a client certificate
	// and key. The files are at GatewayCertPath, named after the gateway, so this file
	// can't point one at anything else.
	CA         bool `toml:"ca,omitempty"`
	ClientCert bool `toml:"client_cert,omitempty"`
}

// ListedPrice is what a gateway's list said one model costs, in US dollars per million
// tokens. It comes from the list alone, never from a model's replies.
type ListedPrice struct {
	Input      float64  `toml:"input"`
	Output     float64  `toml:"output"`
	CacheRead  *float64 `toml:"cache_read,omitempty"`
	CacheWrite *float64 `toml:"cache_write,omitempty"`
	// Alias is another name a reply may give the same model.
	Alias string `toml:"alias,omitempty"`
}

// ListedPrices are the listed prices of every gateway, by model name and alias.
func ListedPrices(gateways map[string]Gateway) map[string]ListedPrice {
	out := map[string]ListedPrice{}
	names := slices.Sorted(maps.Keys(gateways))
	// Aliases first, so that a name a list has as its own wins over another's alias.
	for _, name := range names {
		for _, p := range gateways[name].Prices {
			if p.Alias != "" {
				out[p.Alias] = p
			}
		}
	}
	for _, name := range names {
		maps.Copy(out, gateways[name].Prices)
	}
	return out
}

// The files a gateway's certificates are kept in, under GatewayCertDir.
const (
	GatewayCAFile   = "ca.pem"
	GatewayCertFile = "client.pem"
	GatewayKeyFile  = "client.key"
)

// gatewayCertsDir holds a folder of certificates for each gateway, under the omni home,
// which every sandbox hides.
const gatewayCertsDir = "certs/gateways"

// GatewayCertDir is where a gateway's certificates are kept.
func GatewayCertDir(home, name string) string {
	return filepath.Join(home, filepath.FromSlash(gatewayCertsDir), name)
}

// GatewayCertPath is one of a gateway's certificate files.
func GatewayCertPath(home, name, file string) string {
	return filepath.Join(GatewayCertDir(home, name), file)
}

// SaveGatewayCert writes one of a gateway's certificate files, which only its owner can
// read, in one step.
func SaveGatewayCert(home, name, file string, data []byte) error {
	if err := CheckGatewayName(name); err != nil {
		return err
	}
	return replaceFile(GatewayCertPath(home, name, file), data)
}

// RemoveGatewayCerts removes some of a gateway's certificate files, or all of them and
// their folder if none is named. A file that isn't there is no error.
func RemoveGatewayCerts(home, name string, files ...string) error {
	if err := CheckGatewayName(name); err != nil {
		return err
	}
	if len(files) == 0 {
		if err := os.RemoveAll(GatewayCertDir(home, name)); err != nil {
			return fmt.Errorf("config: %w", err)
		}
		return nil
	}
	for _, f := range files {
		if err := os.Remove(GatewayCertPath(home, name, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("config: %w", err)
		}
	}
	return nil
}

type rawGateways struct {
	Backends map[string]Gateway `toml:"backends"`
}

// GatewaysPath returns the path of the gateways file under home.
func GatewaysPath(home string) string {
	return filepath.Join(home, filepath.FromSlash(GatewaysConfigName))
}

// LoadGateways reads the gateways file. A missing file is no gateways.
func LoadGateways(home string) (map[string]Gateway, error) {
	path := GatewaysPath(home)
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Gateway{}, nil
	}
	if err != nil {
		return nil, err
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return nil, fmt.Errorf("%s is %04o, so anyone could change where prompts go: fix with chmod %04o %s", path, perm, gatewaysPerm, path)
	}
	var r rawGateways
	if _, err := toml.DecodeFile(path, &r); err != nil {
		return nil, err
	}
	if r.Backends == nil {
		r.Backends = map[string]Gateway{}
	}
	return r.Backends, nil
}

// SaveGateways replaces the gateways file in one step.
func SaveGateways(home string, gateways map[string]Gateway) error {
	var b bytes.Buffer
	b.WriteString("# Written by omni for its clients. A key is never here, only the name of one in\n")
	b.WriteString("# ~/.omni/credentials. What omni.conf declares wins over this file.\n")
	if err := toml.NewEncoder(&b).Encode(rawGateways{Backends: gateways}); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return replaceFile(GatewaysPath(home), b.Bytes())
}

// replaceFile swaps a file for one holding data, which only its owner can read.
func replaceFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*") // CreateTemp makes it 0600
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("config: %w", err)
	}
	// On disk before the rename, or a power cut could leave an empty file in its place.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}

// loadGatewayLayer declares the gateways as backends, under omni.conf. As with the
// app layer, nothing a client wrote may stop omni loading, so what would be fatal in
// a person's own file is reported and that gateway is left out.
func loadGatewayLayer(e *Effective, home string) {
	path := GatewaysPath(home)
	gateways, err := LoadGateways(home)
	if err != nil {
		e.Issues = append(e.Issues, Issue{Message: fmt.Sprintf("ignored: %v", err), Source: path, Level: LevelWarning})
		return
	}
	raw := make(map[string]rawBackend, len(gateways))
	for name, g := range gateways {
		if g.holdsCredential() {
			e.Issues = append(e.Issues, Issue{
				Path:    "backends",
				Message: "ignored a gateway that looks like it holds a credential: remove it and add it again",
				Source:  path,
				Level:   LevelWarning,
			})
			continue
		}
		raw[name] = g.backend(home, name)
	}
	var issues []Issue
	applyBackends(e, raw, func(string) string { return path }, &issues)
	for _, iss := range issues {
		if iss.Level == LevelFatal {
			iss.Level = LevelWarning
		}
		e.Issues = append(e.Issues, iss)
	}
	e.ListedPrices = ListedPrices(gateways)
	for name, g := range gateways {
		if b, ok := e.Backends.V[name]; ok {
			b.Gateway, b.Offered = true, append(g.Models[:len(g.Models):len(g.Models)], g.Listed...)
			b.Sees = g.sees()
			e.Backends.V[name] = b
		}
	}
}

// sees is what the gateway's last list said about pictures, by model.
func (g Gateway) sees() map[string]bool {
	said := make(map[string]bool, len(g.ImageModels)+len(g.TextModels))
	for _, m := range g.TextModels {
		said[m] = false
	}
	for _, m := range g.ImageModels {
		said[m] = true
	}
	return said
}

// holdsCredential says scanCredentials would refuse this gateway, which would stop
// omni loading. It looks where that does.
func (g Gateway) holdsCredential() bool {
	values := append([]string{g.BaseURL, g.APIKeyEnv}, g.APIKeyHelper...)
	return slices.ContainsFunc(append(values, slices.Collect(maps.Values(g.Headers))...), looksLikeCredential)
}

func (g Gateway) backend(home, name string) rawBackend {
	r := rawBackend{
		BaseURL: &g.BaseURL, APIStyle: &g.APIStyle, Headers: g.Headers, APIKeyHelper: g.APIKeyHelper,
		AuthScheme: nonEmpty(g.AuthScheme), APIKeyEnv: nonEmpty(g.APIKeyEnv), Model: nonEmpty(g.Model),
	}
	if g.CA {
		r.CAFile = nonEmpty(GatewayCertPath(home, name, GatewayCAFile))
	}
	if g.ClientCert {
		r.ClientCertFile = nonEmpty(GatewayCertPath(home, name, GatewayCertFile))
		r.ClientKeyFile = nonEmpty(GatewayCertPath(home, name, GatewayKeyFile))
	}
	return r
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// GatewayKeyEnv names the entry in ~/.omni/credentials that holds a gateway's key. A
// client never chooses it. If it could, a gateway could be pointed at a key that
// belongs to something else, such as ANTHROPIC_API_KEY, and be sent it.
func GatewayKeyEnv(name string) string {
	return "OMNI_GATEWAY_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_KEY"
}

// reservedGatewayNames mean something else where a backend's name goes: the first two
// are accounts in native.provider_max_inflight.
var reservedGatewayNames = []string{"anthropic", "openai", "native", "default"}

// CheckGatewayName says why a gateway can't have this name, in words to show. The
// words never repeat it, as it may be a key pasted into the wrong field.
func CheckGatewayName(name string) error {
	if !backendNameRe.MatchString(name) || len(name) > maxGatewayName || looksLikeCredential(name) {
		return fmt.Errorf("a gateway's name can have lowercase letters, digits, - and _, starts with a letter or digit, and is %d characters at most", maxGatewayName)
	}
	if slices.Contains(reservedGatewayNames, name) {
		return errors.New("omni uses that name for something else: choose another")
	}
	return nil
}

// CleanGatewayURL returns a URL as a gateway stores it, or says why it can't be one,
// in words to show. The words never repeat the URL, which may have a key in it.
func CleanGatewayURL(raw string) (string, error) {
	const shape = "It should look like https://gateway.example.com"
	clean := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(clean)
	if err != nil || u.Host == "" {
		return "", errors.New("that isn't a URL. " + shape)
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(clean, "#") || looksLikeCredential(clean) {
		return "", errors.New("the URL can't hold a user name, a password, a query, a fragment or a key: a key goes in its own field")
	}
	if strings.ContainsFunc(u.Hostname(), func(r rune) bool { return r >= 0x80 }) {
		return "", errors.New("write the host in plain characters, with its xn-- form if it has one: letters from other alphabets can look like a host they aren't")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && net.ParseIP(u.Hostname()) != nil && isLoopbackAddr(u.Host):
	case u.Scheme == "http" && strings.EqualFold(u.Hostname(), "localhost"):
		return "", errors.New("use the address, http://127.0.0.1, and not localhost: a name is whatever the resolver says it is")
	case u.Scheme == "http":
		return "", errors.New("omni won't send prompts or a key over plain http to another machine: use https")
	default:
		return "", errors.New("a gateway's URL starts with https://, or http:// on this machine")
	}
	path := strings.TrimRight(u.Path, "/")
	for _, suffix := range slices.Concat(agentRequestSuffixes, gatewayRequestSuffixes) {
		if strings.HasSuffix(path, suffix) {
			return "", fmt.Errorf("leave %s off the end, as omni adds the API's own path", suffix)
		}
	}
	return clean, nil
}

// gatewayRequestSuffixes are the paths a native session and a test call add that an
// agent's don't.
var gatewayRequestSuffixes = []string{"/v1/responses", "/v1/models"}

// ValidAPIStyle reports whether s is a style a gateway can have. A gateway is an address
// and a key, and anthropic-vertex needs a project and a location too, so it is a
// [backends] table's style and not a gateway's.
func ValidAPIStyle(s string) bool { return validAPIStyle(s) && s != APIStyleAnthropicVertex }

// ValidAuthScheme reports whether s says how to send a key. Empty leaves it to the
// style.
func ValidAuthScheme(s string) bool {
	return s == "" || s == AuthSchemeAPIKey || s == AuthSchemeBearer
}

var (
	headerNameRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	// credentialHeaderRe is any header a credential is likely to travel in. Headers
	// are stored in config, so they're for routing, and a key goes in its own field.
	// The short words only count as a whole word of the name, so X-Accessory and
	// X-Side aren't caught by them.
	credentialHeaderRe = regexp.MustCompile(`(?i)auth|key|token|secret|password|cookie|signature|credential|bearer|(^|-)(pass|pwd|sid|access|jwt)(-|$)`)
)

// ParseHeaderLines reads headers as a person wrote them, each "Name: value". Blank
// lines are skipped. An error says which line and never repeats a value.
func ParseHeaderLines(lines []string) (map[string]string, error) {
	var out map[string]string
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, fmt.Errorf("header line %d needs a name and a value, as Name: value", i+1)
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = strings.TrimSpace(value)
	}
	return out, nil
}

// HeaderLines is ParseHeaderLines backwards, in name order.
func HeaderLines(headers map[string]string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		out = append(out, name+": "+headers[name])
	}
	return out
}

// CheckGatewayHeaders says why these headers can't be stored, in words to show. The
// words name a header and never repeat a value.
func CheckGatewayHeaders(headers map[string]string) error {
	if len(headers) > maxGatewayHeaders {
		return fmt.Errorf("a gateway can have %d headers at most", maxGatewayHeaders)
	}
	for name, value := range headers {
		if !headerNameRe.MatchString(name) {
			return errors.New("a header's name can have letters, digits and -, and 64 characters at most")
		}
		if looksLikeCredential(name) {
			return errors.New("a header's name looks like a key: a key goes in its own field")
		}
		if credentialHeaderRe.MatchString(name) || looksLikeCredential(value) {
			return fmt.Errorf("%s looks like it holds a credential, and headers are kept in config: a key goes in its own field", name)
		}
		if len(value) > 1024 || strings.ContainsFunc(value, isControl) {
			return fmt.Errorf("%s has a value omni can't send", name)
		}
	}
	return nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

// CheckGatewayModels says why these can't be a gateway's models, in words to show.
func CheckGatewayModels(models []string) error {
	if len(models) > maxGatewayModels {
		return fmt.Errorf("a gateway can have %d models at most", maxGatewayModels)
	}
	for _, m := range models {
		if !ValidModelName(m) {
			return fmt.Errorf("%q can't be a model's name", m)
		}
	}
	return nil
}

// CheckGatewayKey says why this can't be a key, in words to show. The words never
// repeat it.
func CheckGatewayKey(key string) error {
	if key == "" {
		return errors.New("the key is empty")
	}
	if len(key) > maxGatewayKey {
		return errors.New("that's too long to be a key")
	}
	for _, r := range key {
		if r <= ' ' || r >= 0x7f {
			return errors.New("a key has no spaces or line breaks, and only plain characters")
		}
	}
	return nil
}

// CheckGatewayHelper says why this can't be a key helper, in words to show. The
// program has to be a file only its owner can change, which keyhelper checks again
// each time it runs.
func CheckGatewayHelper(command []string) error {
	if len(command) == 0 || !filepath.IsAbs(command[0]) {
		return errors.New("a key helper starts with the program's absolute path")
	}
	if slices.ContainsFunc(command, looksLikeCredential) {
		return errors.New("a key helper can't be given a key, as its arguments are kept in config: have the program find it")
	}
	fi, err := os.Stat(command[0])
	if err != nil {
		return fmt.Errorf("%s can't be found", command[0])
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a program", command[0])
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s can be changed by others, and it would run as you: fix with chmod go-w", command[0])
	}
	if fi.Mode().Perm()&0o100 == 0 {
		return fmt.Errorf("%s can't be run: fix with chmod u+x", command[0])
	}
	return nil
}

// SameOrigin reports whether two URLs reach the same server, scheme included. A key
// was given for one server, so it doesn't follow a gateway to another.
func SameOrigin(a, b string) bool {
	ua, err := url.Parse(a)
	if err != nil {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil {
		return false
	}
	return ua.Scheme == ub.Scheme && ua.Host != "" && ua.Host == ub.Host
}
