package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// stopGrace is how long a server gets to stop once it has been told to.
const stopGrace = 2 * time.Second

// serverEnv are the only variables offered to a server. The sandbox keeps to its own
// list, and this holds without one: nothing from the daemon's environment reaches a
// server by being left in.
var serverEnv = []string{"PATH", "USER", "LOGNAME", "SHELL", "TZ", "LANG", "LC_ALL"}

// serverPATH is the daemon's PATH less any empty or relative entry, which would be
// looked in from wherever the server starts.
func serverPATH() string {
	var keep []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir != "" && filepath.IsAbs(dir) {
			keep = append(keep, dir)
		}
	}
	return strings.Join(keep, string(filepath.ListSeparator))
}

// connectStdio starts a server and connects to it. Variables it declares are set by
// env inside the sandbox, because a variable handed to the sandbox's own wrapper
// would run before confinement does: LD_PRELOAD is one. The sandbox would drop them
// in any case.
//
// secrets are what a person bound to exactly this command. See withSecrets.
func connectStdio(ctx context.Context, env tools.Env, s Server, esc tools.Escalation, offer offer, secrets []auth.EnvSecret) (*client, error) {
	cmd := tools.Command{Argv: withSecrets(argv(s), secrets), Dir: s.Dir, Escalation: esc}
	if s.Dir == "" {
		cmd.Dir, cmd.Neutral = tools.NeutralDir, true
	}
	for _, name := range serverEnv {
		if value, ok := os.LookupEnv(name); ok {
			if name == "PATH" {
				value = serverPATH()
			}
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	// A server with secrets gets a home and caches of its own: the session's scratch
	// is the session's to write, and npx, pip and the rest read their settings and
	// packages from there.
	cleanup := func() {}
	if len(secrets) > 0 {
		sweepPrivateOnce()
		private, err := makePrivate(os.TempDir())
		if err != nil {
			return nil, err
		}
		cmd.Private = private.path
		cleanup = private.remove
	}
	svc, err := tools.StartService(env, cmd)
	if err != nil {
		cleanup()
		return nil, err
	}
	// The private folder goes once the server has, whenever that is: a server that
	// didn't stop when asked may end later, and its folder holds what it wrote with
	// the secret.
	go func() {
		<-svc.Done()
		cleanup()
	}()
	if err := giveSecrets(svc, secrets); err != nil {
		svc.Stop(stopGrace)
		return nil, err
	}
	stopServer, err := recordServer(svc, s, offer.record)
	if err != nil {
		svc.Stop(stopGrace)
		return nil, err
	}
	var pipe io.ReadWriteCloser = servicePipe{svc}
	scrub := func(text string) string { return text }
	if len(secrets) > 0 {
		pipe = &scrubbedPipe{servicePipe: servicePipe{svc}, secrets: secrets}
		scrub = func(text string) string { return redactSecrets(text, secrets) }
	}
	// A line past the limit ends the connection: there's no way back into step
	// after one.
	transport := &taskTransport{
		Transport: &sdk.IOTransport{Reader: pipe, Writer: pipe, MaxLineLength: maxMessage},
		follow:    offer.follow,
		caps:      offer.options.Capabilities,
	}
	return connect(ctx, transport, offer, stopServer, func() error {
		if !svc.Ended() {
			return nil
		}
		hint := relativeHint(s)
		if text := strings.TrimSpace(scrub(svc.Stderr())); text != "" {
			return fmt.Errorf("the server exited, and its last output was: %s%s", text, hint)
		}
		return errors.New("the server exited" + hint)
	})
}

// relativeHint is what an exit error adds for a server with no cwd whose program or
// arguments name a file by a relative path, as node server.js does: it starts in /,
// where that file isn't.
func relativeHint(s Server) string {
	if s.Dir != "" {
		return ""
	}
	words := append([]string{s.Command}, s.Args...)
	for i, w := range words {
		// A flag, a full path, an npm package (@scope/name, name@1.2) or an address
		// is no file relative to where it starts.
		if i > 0 && strings.HasPrefix(w, "-") || w == "" || filepath.IsAbs(w) || strings.Contains(w, "@") || strings.Contains(w, "://") {
			continue
		}
		if strings.Contains(w, "/") || filepath.Ext(w) != "" {
			return fmt.Sprintf(". It started in %s, as its entry sets no cwd, so a file named by a relative path such as %q isn't found there: set cwd to that file's folder", tools.NeutralDir, w)
		}
	}
	return ""
}

// servicePipe is a service as the SDK wants its two ends. Closing either is closing
// stdin, which is how a server is told to go. Stop does the rest.
type servicePipe struct{ svc *tools.Service }

func (p servicePipe) Read(b []byte) (int, error) {
	n, err := p.svc.Read(b)
	if errors.Is(err, io.ErrClosedPipe) {
		err = io.EOF
	}
	return n, err
}

func (p servicePipe) Write(b []byte) (int, error) { return p.svc.Write(b) }
func (p servicePipe) Close() error                { return p.svc.CloseStdin() }

// Launch is how a stdio server is started, inside the sandbox, which is what a secret
// for one is bound to. It is empty for any other server.
func (s Server) Launch() []string {
	if s.URL != "" || s.Command == "" || s.launcher != nil || s.own != nil || s.dial != nil {
		return nil
	}
	return argv(s)
}

// LaunchDir is the folder a stdio server starts in, when its entry names one, as a
// secret is bound to it. Empty is omni's own start, which nothing can change.
func (s Server) LaunchDir() string {
	if s.Launch() == nil || s.Dir == "" {
		return ""
	}
	return filepath.Clean(s.Dir)
}

// argv is what runs inside the sandbox, which is what an approval shows.
func argv(s Server) []string {
	var out []string
	if len(s.Env) > 0 {
		out = append(out, "/usr/bin/env")
		for _, k := range sortedKeys(s.Env) {
			out = append(out, k+"="+s.Env[k])
		}
	}
	return append(append(out, s.Command), s.Args...)
}

// recordServer puts a running server on the log, and returns what stops it. A server
// belongs to no call, so nothing else would tell a new run of the session that it
// was left running, in its sandbox and with the access it was approved. The record
// is closed only once the process is gone: a server that would not stop is left
// open for the next run to try again.
func recordServer(svc *tools.Service, s Server, record func(event.Item) error) (stop func(), err error) {
	if record == nil {
		return func() { svc.Stop(stopGrace) }, nil
	}
	ref, err := svc.Process()
	if err != nil {
		return nil, fmt.Errorf("the server could not be identified, so it is not running: %w", err)
	}
	item := event.Item{ID: event.ItemID("mcp-server:" + s.Name + ":" + randomID()), Version: event.Version,
		Body: event.MCPServer{Server: s.Name, State: event.ServerRunning, Process: &ref}}
	if err := record(item); err != nil {
		return nil, fmt.Errorf("the server could not be logged, so it is not running: %w", err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			svc.Stop(stopGrace)
			if !svc.Ended() {
				return
			}
			item.Body = event.MCPServer{Server: s.Name, State: event.ServerStopped, Process: &ref}
			_ = record(item)
		})
	}, nil
}

// secretPrelude names the shell that a server with secrets is started under, which is
// what $0 is in it, so that it says what it is in a process list.
const secretPrelude = "omni-mcp-secrets"

// withSecrets starts a server under a shell that reads each secret from stdin, one
// line each, exports it, and then becomes the server, which has the rest of stdin.
// So a value is never on a command line, where a process list shows it and where an
// approval and the log have the command, and never in what the sandbox's wrapper is
// given, as that runs outside confinement and drops such names anyway. The names
// were checked when they were bound, and are all that's in the script.
func withSecrets(argv []string, secrets []auth.EnvSecret) []string {
	if len(secrets) == 0 {
		return argv
	}
	var script strings.Builder
	for _, e := range secrets {
		fmt.Fprintf(&script, "IFS= read -r %s || exit 70; export %s; ", e.Name, e.Name)
	}
	script.WriteString(`exec "$@"`)
	return append([]string{"/bin/sh", "-c", script.String(), secretPrelude}, argv...)
}

// giveSecrets writes what withSecrets reads. It goes before anything else is sent,
// and a pipe holds it until the shell gets to it.
func giveSecrets(svc *tools.Service, secrets []auth.EnvSecret) error {
	if len(secrets) == 0 {
		return nil
	}
	var lines strings.Builder
	for _, e := range secrets {
		lines.WriteString(e.Value.Reveal())
		lines.WriteByte('\n')
	}
	if _, err := svc.Write([]byte(lines.String())); err != nil {
		return errors.New("the server's secrets couldn't be given to it, so it isn't running")
	}
	return nil
}

// removedSecret is what a secret is replaced by in what a server says.
const removedSecret = "[secret removed]"

// redactSecrets takes every secret out of a text.
func redactSecrets(text string, secrets []auth.EnvSecret) string {
	for _, e := range secrets {
		if v := e.Value.Reveal(); v != "" {
			text = strings.ReplaceAll(text, v, removedSecret)
		}
	}
	return text
}

// scrubbedPipe is a server's stdout with its secrets taken out, before the SDK or
// anything else reads a byte of it. A server has the values, so this can't stop one
// encoding a value on purpose. It stops the ordinary failure: a server that prints
// its environment, or an error that quotes its configuration, putting a secret in a
// result, which is the model's context and the session's log. An ending that could
// be the start of a secret is held back until the next read says whether it is, so a
// line split across reads is caught, and nothing longer than a secret waits.
type scrubbedPipe struct {
	servicePipe
	secrets []auth.EnvSecret

	held []byte
	out  []byte
	err  error
}

func (p *scrubbedPipe) Read(b []byte) (int, error) { return p.readFrom(p.servicePipe, b) }

func (p *scrubbedPipe) readFrom(r io.Reader, b []byte) (int, error) {
	buf := make([]byte, 32<<10)
	for len(p.out) == 0 {
		if p.err != nil {
			return 0, p.err
		}
		n, err := r.Read(buf)
		p.held = append(p.held, buf[:n]...)
		p.err = err
		data := []byte(redactSecrets(string(p.held), p.secrets))
		keep := 0
		if err == nil {
			for _, e := range p.secrets {
				keep = max(keep, partialSuffix(data, e.Value.Reveal()))
			}
		}
		p.out = append(p.out, data[:len(data)-keep]...)
		p.held = append(p.held[:0], data[len(data)-keep:]...)
	}
	n := copy(b, p.out)
	p.out = p.out[n:]
	return n, nil
}

// partialSuffix is how long the end of data is that matches the start of secret.
func partialSuffix(data []byte, secret string) int {
	for k := min(len(secret)-1, len(data)); k > 0; k-- {
		if strings.HasSuffix(string(data[len(data)-k:]), secret[:k]) {
			return k
		}
	}
	return 0
}
