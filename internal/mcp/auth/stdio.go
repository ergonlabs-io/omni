package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// A stdio server is a command in a session's sandbox, so a secret for one has to go
// into the sandbox, which is what an HTTP server's never does. The rules for that:
//
//   - A person binds a secret to one command in one project: the project's ID, and
//     the exact words the server is launched with, its own environment included,
//     and the folder it starts in, when its entry names one (cwd): a program named
//     by a relative path is whatever is in that folder. Change any of them and the
//     binding no longer matches, so it isn't used. A project's ID covers its
//     worktrees, and no other repository can match it, however its file names the
//     same command.
//   - The value is put under one name, which has to be named like a credential. That
//     keeps a binding from setting what changes how a program loads or a shell starts,
//     or anything omni sets for every command.
//   - Provider credentials can't be bound, by their names or by their values.
//   - Nothing here hands a value to a file, a command line or a log. The mcp package
//     gives it to the server on its stdin, inside the sandbox, and takes it out of
//     everything the server says.

// Command is what a secret for a stdio server is bound to.
type Command struct {
	// Project is the project's ID. Without one there is nothing to bind to.
	Project string
	// Argv is how the server is launched, environment and all.
	Argv []string
	// Dir is the folder it starts in, when its entry names one.
	Dir string
}

// key is a Command in the form bindings are kept under.
func (c Command) key() (string, error) {
	if strings.TrimSpace(c.Project) == "" {
		return "", refusal("a secret for a stdio server is bound to a project, and this has none")
	}
	if len(c.Argv) == 0 || c.Argv[0] == "" {
		return "", refusal("that server has no command")
	}
	// A command with no folder of its own is kept under the key it always was, so
	// what was bound to it before still is. One with a folder never was: a binding
	// made for it before the folder counted no longer matches, and is made again.
	var data []byte
	var err error
	if c.Dir == "" {
		data, err = json.Marshal(struct {
			Project string
			Argv    []string
		}{c.Project, c.Argv})
	} else {
		data, err = json.Marshal(struct {
			Project string
			Argv    []string
			Dir     string
		}{c.Project, c.Argv, c.Dir})
	}
	if err != nil {
		return "", refusal("that command can't be bound")
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// shortID is how a person names a binding: enough of its key to tell it apart.
func shortID(key string) string { return key[:12] }

// EnvSecret is one value a stdio server gets, under the name it gets it by.
type EnvSecret struct {
	Name  string
	Value Secret
}

// minEnvSecret is the shortest value accepted, for the same reason as a token's.
const minEnvSecret = minStaticToken

// maxEnvSecret keeps a value to one line that a shell reads without trouble.
const maxEnvSecret = 16 << 10

// envName is a name a secret can go by.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// credentialWords are what a credential's name has in it. AUTH has to be a whole
// word of the name, as it is in config's own list.
var credentialWords = []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "PAT"}

// providerEnvWords mark a variable that a model provider's tools read a key from.
// A name with one of these and a credential word is refused, whatever the value.
// AWS and Google are refused whole: their keys reach Bedrock and Vertex.
var providerEnvWords = []string{
	"ANTHROPIC", "CLAUDE", "OPENAI", "CODEX", "OPENROUTER", "GEMINI", "GOOGLE", "VERTEX", "XAI",
	"MISTRAL", "COHERE", "GROQ", "DEEPSEEK", "TOGETHER", "PERPLEXITY", "FIREWORKS", "AWS", "BEDROCK", "AZURE",
}

// refusedEnvName says why a name can't carry a secret, or "" if it can.
func refusedEnvName(name string) string {
	if !envName.MatchString(name) {
		return "that isn't a variable's name"
	}
	upper := strings.ToUpper(name)
	words := strings.Split(upper, "_")
	for _, prefix := range []string{"LD_", "DYLD_", "OMNI_", "BASH_", "GLIBC_", "NODE_", "PYTHON", "NPM_", "GIT_"} {
		if strings.HasPrefix(upper, prefix) {
			return "names starting " + prefix + " change how a program runs, and a secret can't go by one"
		}
	}
	credential := slices.Contains(words, "AUTH")
	for _, w := range credentialWords {
		if (w == "PAT" && slices.Contains(words, w)) || (w != "PAT" && strings.Contains(upper, w)) {
			credential = true
		}
	}
	if !credential {
		return "a secret goes under a name a credential goes by, with KEY, TOKEN, SECRET, PASSWORD or CREDENTIAL in it, so that it can't change how a program runs"
	}
	for _, w := range providerEnvWords {
		if slices.Contains(words, w) || strings.Contains(upper, w+"_") {
			return "that's a name a model provider's key goes by, and provider credentials can't be bound to an MCP server"
		}
	}
	return ""
}

// validEnvSecret says whether a value can go to a server as it is, and be found in
// what the server says. JSON escapes a quote, a backslash and Go's encoder escapes
// <, > and &, so a value with one of those could come back in a form the scrub
// wouldn't recognise.
func validEnvSecret(value string) bool {
	if len(value) > maxEnvSecret || !validToken(value) {
		return false
	}
	return !strings.ContainsAny(value, `"\<>&`)
}

// commandBinding is a stdio server's secrets.
type commandBinding struct {
	commandMeta
	values map[string]Secret
}

// commandMeta is everything about one that isn't a secret.
type commandMeta struct {
	Project string
	Server  string // what the server was called when it was bound, for a person
	Argv    []string
	Dir     string `json:",omitempty"`
}

func (b *commandBinding) clone() *commandBinding {
	out := &commandBinding{commandMeta: b.commandMeta, values: maps.Clone(b.values)}
	out.Argv = slices.Clone(b.Argv)
	return out
}

// BoundCommand is one stdio binding as a person may see it. Like BoundServer it has no
// field that could hold a secret: names, never values.
type BoundCommand struct {
	ID      string   `json:"id"`
	Project string   `json:"project"`
	Server  string   `json:"server"`
	Command []string `json:"command"`
	// Dir is the folder the command starts in, when its entry names one.
	Dir   string   `json:"dir,omitempty"`
	Names []string `json:"names"`
}

func (b *commandBinding) bound(key string) BoundCommand {
	return BoundCommand{
		ID: shortID(key), Project: b.Project, Server: b.Server,
		Command: slices.Clone(b.Argv), Dir: b.Dir, Names: slices.Sorted(maps.Keys(b.values)),
	}
}

// SetEnv binds a secret to one command, under one name. server is only what the
// person knows it as.
func (m *Manager) SetEnv(c Command, server, name, value string) (BoundCommand, error) {
	key, err := c.key()
	if err != nil {
		return BoundCommand{}, err
	}
	if why := refusedEnvName(name); why != "" {
		return BoundCommand{}, refusal(fmt.Sprintf("%s can't be given a secret: %s", name, why))
	}
	value = strings.TrimSpace(value)
	switch {
	case !validEnvSecret(value):
		return BoundCommand{}, refusal(`that secret can't be used: it has spaces, control characters or one of " \ < > & in it, or is over 16 KiB`)
	case len(value) < minEnvSecret:
		return BoundCommand{}, refusal("that secret is too short to be real")
	case providerKey(value, m.known()):
		return BoundCommand{}, refusal("that's a model provider's key, and provider credentials can't be bound to an MCP server")
	}
	m.ensure()
	m.mu.Lock()
	old := m.data.Commands[key]
	next := &commandBinding{commandMeta: commandMeta{Project: c.Project, Server: server, Argv: slices.Clone(c.Argv), Dir: c.Dir}, values: map[string]Secret{}}
	if old != nil {
		next = old.clone()
		next.Server = server
	}
	next.values[name] = NewSecret(value)
	m.data.Commands[key] = next
	m.mu.Unlock()
	if err := m.save(); err != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if old == nil {
			delete(m.data.Commands, key)
		} else {
			m.data.Commands[key] = old
		}
		return BoundCommand{}, err
	}
	if m.opts.Seen != nil {
		m.opts.Seen(value)
	}
	return next.bound(key), nil
}

// Env is what a command gets: every secret bound to exactly it, by name. Nothing is
// an answer too, for a command with nothing bound or a keychain that can't be read,
// and the server then starts as it would have without.
func (m *Manager) Env(c Command) []EnvSecret {
	key, err := c.key()
	if err != nil {
		return nil
	}
	m.ensure()
	m.mu.Lock()
	b := m.data.Commands[key]
	var out []EnvSecret
	if b != nil {
		for _, name := range slices.Sorted(maps.Keys(b.values)) {
			out = append(out, EnvSecret{Name: name, Value: b.values[name]})
		}
	}
	m.mu.Unlock()
	if m.opts.Seen != nil {
		for _, e := range out {
			m.opts.Seen(e.Value.Reveal())
		}
	}
	return out
}

// EnvFor says what's bound to a command, as a person may see it, and whether
// anything is.
func (m *Manager) EnvFor(c Command) (BoundCommand, bool) {
	key, err := c.key()
	if err != nil {
		return BoundCommand{}, false
	}
	m.ensure()
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.data.Commands[key]
	if b == nil {
		return BoundCommand{}, false
	}
	return b.bound(key), true
}

// ListEnv says what's bound to stdio servers.
func (m *Manager) ListEnv() ([]BoundCommand, error) {
	m.ensure()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failed {
		return nil, refusal("the keychain can't be read")
	}
	out := []BoundCommand{}
	for key, b := range m.data.Commands {
		out = append(out, b.bound(key))
	}
	slices.SortFunc(out, func(a, b BoundCommand) int {
		return strings.Compare(a.Project+"\x00"+a.Server+"\x00"+a.ID, b.Project+"\x00"+b.Server+"\x00"+b.ID)
	})
	return out, nil
}

// UnsetEnv forgets a secret, by the ID ListEnv gave its binding. With no name it
// forgets all of that binding's.
func (m *Manager) UnsetEnv(id, name string) error {
	if len(id) < 6 {
		return refusal("that ID is too short: use the one omni mcp list shows")
	}
	m.ensure()
	m.mu.Lock()
	var keys []string
	for key := range m.data.Commands {
		if strings.HasPrefix(key, id) {
			keys = append(keys, key)
		}
	}
	if len(keys) != 1 {
		m.mu.Unlock()
		if len(keys) == 0 {
			return refusal("no stdio server's secret has that ID")
		}
		return refusal("more than one binding starts with that ID: give more of it")
	}
	key := keys[0]
	old := m.data.Commands[key]
	next := old.clone()
	if name == "" {
		clear(next.values)
	} else if _, ok := next.values[name]; !ok {
		m.mu.Unlock()
		return refusal("nothing is bound under that name")
	} else {
		delete(next.values, name)
	}
	if len(next.values) == 0 {
		delete(m.data.Commands, key)
	} else {
		m.data.Commands[key] = next
	}
	m.mu.Unlock()
	if err := m.save(); err != nil {
		m.mu.Lock()
		m.data.Commands[key] = old
		m.mu.Unlock()
		return err
	}
	return nil
}
