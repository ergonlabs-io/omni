package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

	URL     string
	Headers map[string]string
	Legacy  bool // it asked for the older HTTP+SSE transport by name

	Problem string
}

// fileServer is a server as .mcp.json has it.
type fileServer struct {
	Type    string            `json:"type"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

var (
	// validName is what a server or tool may be called. Names reach the model as
	// part of the session's own context, so they can't be allowed to say anything.
	validName    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	validEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	placeholder  = regexp.MustCompile(`\$\{([^{}:]*)(:-[^{}]*)?\}`)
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
	var out []Server
	for name, raw := range file.Servers {
		if !validName.MatchString(name) {
			continue
		}
		var entry fileServer
		if err := json.Unmarshal(raw, &entry); err != nil {
			out = append(out, Server{Name: name, Problem: "its entry can't be read: " + err.Error()})
			continue
		}
		out = append(out, entry.server(name))
	}
	return out, nil
}

func (f fileServer) server(name string) Server {
	s := Server{Name: name, Command: f.Command, Args: f.Args, Env: f.Env, URL: f.URL, Headers: f.Headers}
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
		s.Command, s.Args, s.Env = "", nil, nil
		s.Problem = s.expand()
		if s.Problem == "" {
			s.Problem = checkURL(s.URL)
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
	return s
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
	s.Command, s.URL = fill(s.Command), fill(s.URL)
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
// has to be encrypted, and a password in a URL would end up on the log.
func checkURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "its url can't be read"
	}
	if u.User != nil {
		return "its url has a user or password in it"
	}
	switch {
	case u.Host == "":
		return "its url has no host"
	case u.Scheme == "https":
	case u.Scheme == "http" && loopback(u.Hostname()):
	default:
		return "its url isn't https, and only a server on this machine can do without"
	}
	return ""
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
