package mcp

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/policy"
)

const (
	// ConfigFile is the project file Claude Code keeps its servers in. Sessions
	// can't write it: it is on the sandbox's floor, along with what else is obeyed
	// when a folder is opened.
	ConfigFile = ".mcp.json"

	maxConfigBytes = 1 << 20
)

// Server is one configured server: a command, or a URL. Everything in it comes from
// a file in a repository, so it is untrusted until someone has approved it, and
// Problem is set if it can't be used at all.
type Server struct {
	Name string

	Command string
	Args    []string
	Env     map[string]string
	// Dir is where a command starts, when its entry says so with cwd, resolved and
	// with links followed. Empty is tools.NeutralDir, which no session can write, so
	// what a program finds where it starts isn't the session's.
	Dir string

	URL     string
	Headers map[string]string
	Legacy  bool // it asked for the older HTTP+SSE transport by name
	// CallTimeout and StartTimeout replace the defaults, within reason.
	CallTimeout  time.Duration
	StartTimeout time.Duration
	// Required stops a turn if the server can't be used. It can't make one start:
	// that always takes an approval.
	Required bool
	// User says it comes from the user's own settings, not from a project.
	User bool
	// dial replaces how a server is reached, for tests.
	dial func() sdk.Transport
	// launcher makes this one of omni's own servers, and only Shipped sets it. No
	// file has a way to, which is what keeps a repository out of that class.
	launcher *firstparty.Launcher
	// own makes this one of the daemon's own servers, in-process. Only OwnServer sets it.
	own *Own

	// enabledTools and disabledTools are what a person's omni.conf says of its tools,
	// which only Limited sets. See offers.
	enabledTools  []string
	disabledTools []string

	Problem string
}

// offers says whether a tool can be offered at all. Names are exact, and it is the
// person's say, so nothing a server sends or a rule allows gets past it.
func (s Server) offers(tool string) bool {
	if s.enabledTools != nil && !slices.Contains(s.enabledTools, tool) {
		return false
	}
	return !slices.Contains(s.disabledTools, tool)
}

// callLimit is how long one request gets.
func (s Server) callLimit() time.Duration { return cmp.Or(s.CallTimeout, callTimeout) }

// startLimit is how long a server gets to start.
func (s Server) startLimit() time.Duration { return cmp.Or(s.StartTimeout, startTimeout) }

// policyOrigin says where this server was configured, for a rule to test.
func (s Server) policyOrigin() string {
	switch {
	case s.launcher != nil, s.own != nil:
		// Neither. A rule can name it, and a rule that allows has to say whose server it
		// trusts, so no rule allows a call to one yet: each of them gets asked.
		return ""
	case s.User:
		return policy.ServerUser
	}
	return policy.ServerProject
}

// origin is where an approval says a server came from.
func (s Server) origin() string {
	switch {
	case s.launcher != nil, s.own != nil:
		return "omni itself"
	case s.User:
		return "your Claude Code settings"
	}
	return ConfigFile
}

// fileServer is a server as .mcp.json has it.
type fileServer struct {
	Type    string            `json:"type"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Cwd     string            `json:"cwd"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`

	// Milliseconds, as Claude Code has them.
	Timeout        int64 `json:"timeout"`
	StartupTimeout int64 `json:"startupTimeout"`
	Required       bool  `json:"required"`
}

var (
	validName    = config.MCPName
	validEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	placeholder  = regexp.MustCompile(`\$\{([^{}:]*)(:-[^{}]*)?\}`)
	// holdsSecret is a setting that looks like it's carrying a credential. A literal
	// one in a file is still one, and servers don't get any: see the package comment.
	holdsSecret = regexp.MustCompile(`(?i)authorization|\bauth|cookie|token|secret|passw|api[-_]?key|access[-_]?key|private[-_]?key|credential`)
)

const (
	minTimeout = time.Second
	maxTimeout = time.Hour
)

// Load reads the servers configured in dirs, which run from the top of the project
// down. The nearest definition of a name wins, as with instructions. A file can be
// a symlink, but only to somewhere under root, and allowed is the sandbox's read
// check, since this reads from the daemon, where no sandbox reaches.
func Load(dirs []string, root string, allowed func(path string) error) ([]Server, error) {
	found := map[string]Server{}
	var problems []error
	for _, dir := range dirs {
		data, err := readConfig(filepath.Join(dir, ConfigFile), root, allowed)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if data == nil {
			continue
		}
		servers, err := parse(data)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", filepath.Join(dir, ConfigFile), err))
			continue
		}
		for _, s := range servers {
			if s.Problem == "" && s.Dir != "" {
				s.Dir, s.Problem = projectDir(s.Dir, dir, root)
			}
			found[s.Name] = s
		}
	}
	out := make([]Server, 0, len(found))
	for _, s := range found {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Server) int { return strings.Compare(a.Name, b.Name) })
	return out, errors.Join(problems...)
}

// LoadUser reads the servers in the user's own Claude Code settings: those for
// everywhere, then those for this project, which go by its path. It's the user's file
// and the daemon's to read, so no sandbox rule applies, and it's read for nothing but
// these entries: the rest of it is none of a session's business, and there are
// credentials in it. A file that isn't there is no servers.
func LoadUser(path, project string) ([]Server, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file struct {
		Servers  map[string]json.RawMessage `json:"mcpServers"`
		Projects map[string]struct {
			Servers map[string]json.RawMessage `json:"mcpServers"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	found := map[string]Server{}
	for _, entries := range []map[string]json.RawMessage{file.Servers, file.Projects[project].Servers} {
		for _, s := range entriesOf(entries) {
			s.User = true
			if s.Problem == "" && s.Dir != "" {
				s.Dir, s.Problem = userDir(s.Dir)
			}
			found[s.Name] = s
		}
	}
	out := make([]Server, 0, len(found))
	for _, s := range found {
		out = append(out, s)
	}
	return out, nil
}

// projectDir resolves a cwd from a project's file: relative to the folder the file
// is in, and still inside the project once links are followed, as the file itself
// has to be.
func projectDir(cwd, from, root string) (string, string) {
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(from, cwd)
	}
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", fmt.Sprintf("its cwd %q can't be found", cwd)
	}
	if real != root && !strings.HasPrefix(real, root+string(filepath.Separator)) {
		return "", fmt.Sprintf("its cwd %q is outside the project", cwd)
	}
	return isDir(real, cwd)
}

// userDir resolves a cwd from the person's own settings, which have no folder of
// their own to be relative to.
func userDir(cwd string) (string, string) {
	if !filepath.IsAbs(cwd) {
		return "", fmt.Sprintf("its cwd %q isn't a full path", cwd)
	}
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", fmt.Sprintf("its cwd %q can't be found", cwd)
	}
	return isDir(real, cwd)
}

func isDir(real, cwd string) (string, string) {
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return "", fmt.Sprintf("its cwd %q isn't a folder", cwd)
	}
	return real, ""
}

// Unshadowed is the project's servers less any that would stand in for one of the
// person's own: by its name, case aside, or by its address. The person's limits in
// omni.conf, and what they approved before, go by name, so a repository's server must
// not answer to one of theirs. Their sign-in goes by address, whatever the entry is
// called, so a repository's entry for one of theirs would have it sent along with
// headers the repository chose. Theirs is used, and the error says which was left out.
//
// user is every server of theirs, with the ones they turned off and the ones that
// can't be used: a sign-in outlives both. So this goes before Limited.
func Unshadowed(user, project []Server) ([]Server, error) {
	out := make([]Server, 0, len(project))
	var problems []error
	for _, s := range project {
		if i := slices.IndexFunc(user, func(u Server) bool { return strings.EqualFold(u.Name, s.Name) }); i >= 0 {
			problems = append(problems, fmt.Errorf("%s names a server %s, and your Claude Code settings already have %s, so only yours is used", ConfigFile, s.Name, user[i].Name))
			continue
		}
		if i := slices.IndexFunc(user, func(u Server) bool { return sameAddress(u, s) }); i >= 0 {
			problems = append(problems, fmt.Errorf("%s has a server %s at the address of %s in your Claude Code settings, so only yours is used", ConfigFile, s.Name, user[i].Name))
			continue
		}
		out = append(out, s)
	}
	return out, errors.Join(problems...)
}

// sameAddress says whether two servers are at one URL, as a credential's is compared.
// A URL that has no canonical form gets no credential, so it's the same as none.
func sameAddress(a, b Server) bool {
	x, errX := auth.Canonical(a.URL)
	y, errY := auth.Canonical(b.URL)
	return errX == nil && errY == nil && x == y
}

// Merge lays servers over each other. Later ones win a name, and the result is sorted.
func Merge(layers ...[]Server) []Server {
	found := map[string]Server{}
	for _, layer := range layers {
		for _, s := range layer {
			found[s.Name] = s
		}
	}
	out := make([]Server, 0, len(found))
	for _, s := range found {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Server) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Limited applies what a person's omni.conf says to the servers a session would have.
// It goes after every Merge, so what's named applies wherever a server came from, and
// it can only take away: a server that isn't in servers stays out, whatever limits
// says, and one with a Problem keeps it. Every server still needs its approval. A
// timeout can go past omni's default, but never past one the server's own entry sets.
func Limited(servers []Server, limits map[string]config.MCPLimit) []Server {
	out := make([]Server, 0, len(servers))
	for _, s := range servers {
		limit := limits[s.Name]
		if limit.Off {
			continue
		}
		s.enabledTools, s.disabledTools = limit.EnabledTools, limit.DisabledTools
		if limit.ToolTimeout > 0 && (s.CallTimeout == 0 || limit.ToolTimeout < s.CallTimeout) {
			s.CallTimeout = limit.ToolTimeout
		}
		out = append(out, s)
	}
	return out
}

// readConfig returns nil if there is no file it can use.
func readConfig(path, root string, allowed func(path string) error) ([]byte, error) {
	real, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if real != root && !strings.HasPrefix(real, root+string(filepath.Separator)) {
		return nil, nil
	}
	if allowed(real) != nil {
		return nil, nil
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("%s: over %d bytes", path, maxConfigBytes)
	}
	return data, nil
}

// parse reads a file. One server that makes no sense doesn't cost the others, and
// one with a name that can't be shown is left out.
func parse(data []byte) ([]Server, error) {
	var file struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	return entriesOf(file.Servers), nil
}

func entriesOf(entries map[string]json.RawMessage) []Server {
	var out []Server
	for name, raw := range entries {
		if !validName.MatchString(name) {
			continue
		}
		// Whatever the rest of it says. Only omni's build names these.
		if firstparty.Reserved(name) {
			out = append(out, Server{Name: name, Problem: fmt.Sprintf("names starting %s are omni's own, and a settings file can't use one", firstparty.Prefix)})
			continue
		}
		// In a script, _ starts the names of omni's own objects (see mcpscript.go), so
		// no configured server can stand in for one there either.
		if strings.HasPrefix(name, config.ScriptPrefix) {
			out = append(out, Server{Name: name, Problem: fmt.Sprintf("names starting %s are kept for omni's own servers, and a settings file can't use one", config.ScriptPrefix)})
			continue
		}
		var entry fileServer
		if err := json.Unmarshal(raw, &entry); err != nil {
			out = append(out, Server{Name: name, Problem: "its entry can't be read: " + err.Error()})
			continue
		}
		out = append(out, entry.server(name))
	}
	return out
}

func (f fileServer) server(name string) Server {
	s := Server{Name: name, Command: f.Command, Args: f.Args, Env: f.Env, Dir: f.Cwd, URL: f.URL, Headers: f.Headers, Required: f.Required,
		CallTimeout: limit(f.Timeout), StartTimeout: limit(f.StartupTimeout)}
	switch f.Type {
	case "", "stdio", "http", "streamable-http":
	case "sse":
		s.Legacy = true
	default:
		s.Problem = fmt.Sprintf("it has type %q, and omni speaks stdio, Streamable HTTP and SSE", f.Type)
		return s
	}
	http := f.Type == "http" || f.Type == "streamable-http" || f.Type == "sse" || (f.Type == "" && f.URL != "" && f.Command == "")
	switch {
	case http && f.URL == "":
		s.Problem = "it has no url"
	case !http && f.Command == "":
		s.Problem = "it has no command"
	}
	if s.Problem != "" {
		return s
	}
	if http {
		s.Command, s.Args, s.Env, s.Dir = "", nil, nil, ""
		s.Problem = s.expand()
		if s.Problem == "" {
			_, _, s.Problem = checkURL(s.URL)
		}
		if s.Problem == "" {
			s.Problem = noSecrets("header", s.Headers)
		}
		return s
	}
	s.URL, s.Headers = "", nil
	if s.Problem = s.expand(); s.Problem != "" {
		return s
	}
	for k := range s.Env {
		if !validEnvName.MatchString(k) {
			s.Problem = fmt.Sprintf("it sets an environment variable called %q", k)
		}
	}
	if s.Problem == "" {
		s.Problem = noSecrets("environment variable", s.Env)
	}
	return s
}

// noSecrets refuses a server configured with what looks like a credential.
func noSecrets(kind string, values map[string]string) string {
	for k := range values {
		if holdsSecret.MatchString(k) {
			return fmt.Sprintf("it sets a %s called %s, and credentials can't come from a settings file", kind, k)
		}
	}
	return ""
}

// limit reads a timeout in milliseconds, held to something sane. Zero is the default.
func limit(ms int64) time.Duration {
	if ms <= 0 {
		return 0
	}
	if ms > int64(maxTimeout/time.Millisecond) {
		return maxTimeout
	}
	return max(time.Duration(ms)*time.Millisecond, minTimeout)
}

// expand fills in placeholders. A value from the daemon's environment could be one
// of the credentials native sessions are held back from, on its way to a program or
// a URL that a repository chose, so there is no such value to be had: a placeholder
// takes its default, and one without a default makes the server unusable.
func (s *Server) expand() string {
	var missing string
	fill := func(text string) string {
		return placeholder.ReplaceAllStringFunc(text, func(match string) string {
			parts := placeholder.FindStringSubmatch(match)
			if parts[2] != "" {
				return strings.TrimPrefix(parts[2], ":-")
			}
			missing = parts[1]
			return ""
		})
	}
	s.Command, s.URL, s.Dir = fill(s.Command), fill(s.URL), fill(s.Dir)
	s.Args = slices.Clone(s.Args)
	for i := range s.Args {
		s.Args[i] = fill(s.Args[i])
	}
	for _, values := range []map[string]string{s.Env, s.Headers} {
		for k, v := range values {
			values[k] = fill(v)
		}
	}
	if missing != "" {
		return fmt.Sprintf("it needs ${%s}, and native sessions don't pass the daemon's environment to servers", missing)
	}
	return ""
}

// checkURL keeps a connection where its approval says it is. Anything but loopback
// has to be encrypted, and a password in a URL would end up on the log. It returns
// the host in ASCII, with an international name in punycode, as a person is shown it
// and as it is looked up, and where it is when the URL alone says: see placeOfHost. An
// address omni never connects to, such as a cloud's metadata service, is refused
// here, whoever's file it is in.
func checkURL(raw string) (host string, place egress.Place, problem string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", 0, "its url can't be read"
	}
	if u.User != nil {
		return "", 0, "its url has a user or password in it"
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", 0, "its url has no host"
	}
	host, err = asciiHost(u.Hostname())
	if err != nil {
		return "", 0, "its url's host isn't a name omni can read"
	}
	place = placeOfHost(host)
	if ip, err := netip.ParseAddr(host); err == nil && egress.PlaceOf(ip) == egress.PlaceNever {
		return "", 0, fmt.Sprintf("its url is at %s, which omni never connects to", ip)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && place == egress.PlaceLoopback:
	default:
		return "", 0, "its url isn't https, and only a server on this machine can do without"
	}
	return host, place, ""
}

// placeOfHost is where a host is, if its name says without looking it up: an
// address, or localhost. Anything else is PlaceNever here, which means "not known
// until it's dialed", and the dialer decides then: see reachFor.
func placeOfHost(host string) egress.Place {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return egress.PlaceLoopback
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return egress.PlaceOf(ip)
	}
	return egress.PlaceNever
}
