package mcp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// stopGrace is how long a server gets to stop once it has been told to.
const stopGrace = 2 * time.Second

// serverEnv are the only variables offered to a server. The sandbox keeps to its own
// list, and this holds without one: nothing from the daemon's environment reaches a
// server by being left in.
var serverEnv = []string{"PATH", "USER", "LOGNAME", "SHELL", "TZ", "LANG", "LC_ALL"}

// stdioTransport talks to a server running as a confined process, a JSON message to
// a line.
type stdioTransport struct {
	svc *tools.Service
	mu  sync.Mutex // one message at a time on stdin
}

// startStdio starts a server. Variables it declares are set by env inside the
// sandbox, because a variable handed to the sandbox's own wrapper would run before
// confinement does: LD_PRELOAD is one. The sandbox would drop them in any case.
func startStdio(env tools.Env, s Server, esc tools.Escalation) (*stdioTransport, error) {
	cmd := tools.Command{Argv: argv(s), Dir: env.Workspace, Escalation: esc}
	for _, name := range serverEnv {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	svc, err := tools.StartService(env, cmd)
	if err != nil {
		return nil, err
	}
	return &stdioTransport{svc: svc}, nil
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

// read feeds what the server writes to the client until it stops. A line past the
// limit ends the connection, as there's no way back into step after one.
func (t *stdioTransport) read(c *client) {
	in := bufio.NewReaderSize(t.svc, 64<<10)
	for {
		line, err := readLine(in)
		if err == nil {
			if len(line) > 0 {
				c.deliver(context.Background(), line)
			}
			continue
		}
		why := errors.New("the server sent a message over the size limit")
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
			why = errors.New("the server exited")
			if text := strings.TrimSpace(t.svc.Stderr()); text != "" {
				why = fmt.Errorf("the server exited, and its last output was: %s", text)
			}
		}
		c.fail(why)
		return
	}
}

var errLineTooLong = errors.New("line too long")

func readLine(in *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := in.ReadSlice('\n')
		if len(line)+len(part) > maxMessage {
			return nil, errLineTooLong
		}
		line = append(line, part...)
		switch {
		case err == nil:
			return line[:len(line)-1], nil
		case !errors.Is(err, bufio.ErrBufferFull):
			return nil, err
		}
	}
}

func (t *stdioTransport) send(ctx context.Context, body []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	_, err := t.svc.Write(append(body[:len(body):len(body)], '\n'))
	return false, err
}

func (t *stdioTransport) close() { t.svc.Stop(stopGrace) }
