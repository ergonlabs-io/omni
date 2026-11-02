package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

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
	// These two are lists of names, and not `models`, which C1-75 makes a table of a
	// backend's per-model API styles.
	Models []string `toml:"typed_models,omitempty"`  // typed by a person
	Listed []string `toml:"listed_models,omitempty"` // what the gateway last listed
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
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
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
		raw[name] = g.backend()
	}
	var issues []Issue
	applyBackends(e, raw, func(string) string { return path }, &issues)
	for _, iss := range issues {
		if iss.Level == LevelFatal {
			iss.Level = LevelWarning
		}
		e.Issues = append(e.Issues, iss)
	}
	for name, g := range gateways {
		if b, ok := e.Backends.V[name]; ok {
			b.Gateway, b.Offered = true, append(g.Models[:len(g.Models):len(g.Models)], g.Listed...)
			e.Backends.V[name] = b
		}
	}
}

func (g Gateway) backend() rawBackend {
	return rawBackend{
		BaseURL: &g.BaseURL, APIStyle: &g.APIStyle, Headers: g.Headers, APIKeyHelper: g.APIKeyHelper,
		AuthScheme: nonEmpty(g.AuthScheme), APIKeyEnv: nonEmpty(g.APIKeyEnv), Model: nonEmpty(g.Model),
	}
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

// CheckGatewayName says why a gateway can't have this name, in words to show.
func CheckGatewayName(name string) error {
	if !backendNameRe.MatchString(name) {
		return errors.New("a gateway's name can have lowercase letters, digits, - and _, and starts with a letter or digit")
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
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || looksLikeCredential(clean) {
		return "", errors.New("the URL can't hold a user name, a password, a query or a key: a key goes in its own field")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && isLoopbackAddr(u.Host):
	case u.Scheme == "http":
		return "", errors.New("omni won't send prompts or a key over plain http to another machine: use https")
	default:
		return "", errors.New("a gateway's URL starts with https://, or http:// on this machine")
	}
	path := strings.TrimRight(u.Path, "/")
	for _, suffix := range agentRequestSuffixes {
		if strings.HasSuffix(path, suffix) {
			return "", fmt.Errorf("leave %s off the end, as omni adds the API's own path: use %s://%s%s",
				suffix, u.Scheme, u.Host, strings.TrimSuffix(path, suffix))
		}
	}
	return clean, nil
}

// ValidAPIStyle reports whether s is a style a backend can have.
func ValidAPIStyle(s string) bool { return validAPIStyle(s) }

// ValidAuthScheme reports whether s says how to send a key. Empty leaves it to the
// style.
func ValidAuthScheme(s string) bool {
	return s == "" || s == AuthSchemeAPIKey || s == AuthSchemeBearer
}

var (
	headerNameRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	// credentialHeaderRe is any header a credential is likely to travel in. Headers
	// are stored in config, so they're for routing, and a key goes in its own field.
	credentialHeaderRe = regexp.MustCompile(`(?i)auth|key|token|secret|password|cookie|signature`)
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
