package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/schedule"
)

// An upgrade replaces the omni binary and leaves the daemon it started running. What
// follows is how a later omni finds that daemon, asks what stopping it would cut off,
// and stops and starts it. It speaks only what a daemon of any build answers:
// daemon.version, which needs no handshake, then a handshake in the protocol that
// daemon named. It stops one with SIGTERM, which every build takes as a clean exit.

// stopWait is how long a daemon told to stop has to be gone. It ends the runs, the
// servers and the browsers it started on its way out.
const stopWait = 30 * time.Second

// startWait is how long a daemon started here has to answer.
const startWait = 10 * time.Second

// Running is a daemon that answers on a home's socket.
type Running struct {
	Version  string
	Protocol int
	// PID is the process serving the socket, as the kernel has it, and never what a
	// file says. It is 0 where the platform can't tell.
	PID int

	home string
	c    *api.Client
}

// Probe asks the daemon on home's socket what it is. Close it when done.
func Probe(ctx context.Context, home string) (*Running, error) {
	c, err := api.Connect(ctx, PathsFor(home).Socket)
	if err != nil {
		return nil, err
	}
	var v api.VersionResult
	if err := c.Call(ctx, "daemon.version", api.Empty{}, &v); err != nil {
		c.Close()
		return nil, err
	}
	return &Running{Version: v.Version, Protocol: v.Protocol, PID: c.ServerPID(), home: home, c: c}, nil
}

// Close hangs up.
func (r *Running) Close() error { return r.c.Close() }

// Busy lists what stopping this daemon now would cut off or hold, one line each, for
// a person. An agent working in a terminal isn't among them: its launch process
// writes its session, and it carries on without a daemon. An error means nobody can
// tell. It uses up the connection's one handshake.
func (r *Running) Busy(ctx context.Context, client api.ClientInfo) ([]string, error) {
	if err := r.c.Call(ctx, "daemon.hello", api.HelloParams{Protocol: r.Protocol, Client: client}, nil); err != nil {
		return nil, err
	}
	var busy []string
	for cursor := ""; ; {
		var page api.ListSessionsResult
		if err := r.c.Call(ctx, "session.list", api.ListSessionsParams{Cursor: cursor, Limit: 500}, &page); err != nil {
			return nil, err
		}
		for _, s := range page.Sessions {
			switch {
			case s.State == api.StateRequiresAction:
				busy = append(busy, "session "+sessionName(s)+" is waiting for an answer")
			case s.Kind == event.SessionKind("native") && (s.State == api.StateRunning || s.State == api.StateWaiting):
				busy = append(busy, "session "+sessionName(s)+" is in the middle of a turn")
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}

	var tasks api.ListTasksResult
	if err := r.c.Call(ctx, "task.list", api.ListTasksParams{}, &tasks); err != nil && !noSuchMethod(err) {
		return nil, err
	}
	if n := len(tasks.Tasks); n > 0 {
		busy = append(busy, plural(n, "background task is", "background tasks are")+" unfinished: see omni tasks")
	}

	var schedules api.ListSchedulesResult
	if err := r.c.Call(ctx, "schedule.list", api.ListSchedulesParams{}, &schedules); err != nil && !noSuchMethod(err) {
		return nil, err
	}
	active := 0
	for _, s := range schedules.Schedules {
		if s.State == schedule.Active {
			active++
		}
	}
	if active > 0 {
		busy = append(busy, plural(active, "schedule is", "schedules are")+" active, and a restart holds each until you resume it")
	}
	return busy, nil
}

func sessionName(s api.Session) string {
	if s.Name != "" {
		return strconv.Quote(s.Name)
	}
	return string(s.ID)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func noSuchMethod(err error) bool {
	var refused *api.Error
	return errors.As(err, &refused) && refused.Data.Code == api.CodeMethodNotFound
}

// Stop tells the daemon to exit and waits until it has. A daemon that doesn't is left
// as it is: killing it outright is a person's call.
func (r *Running) Stop(ctx context.Context) error {
	if r.PID <= 0 || r.PID == os.Getpid() {
		return errors.New("daemon: can't tell which process is the daemon")
	}
	if err := terminate(r.PID); err != nil {
		return fmt.Errorf("daemon: stop pid %d: %w", r.PID, err)
	}
	ctx, cancel := context.WithTimeout(ctx, stopWait)
	defer cancel()
	// The lock is the last thing it lets go of. Another pid in the file is a daemon
	// that has taken its place already.
	for held(r.home) && lockPID(r.home) == r.PID {
		select {
		case <-ctx.Done():
			return fmt.Errorf("daemon: pid %d was told to stop and hasn't yet; see %s", r.PID, PathsFor(r.home).Log)
		case <-time.After(20 * time.Millisecond):
		}
	}
	return nil
}

// LockHolder is the pid a daemon that holds home's lock wrote there, or 0 if none
// holds it. It is for telling a person about one that doesn't answer.
func LockHolder(home string) int {
	if !held(home) {
		return 0
	}
	return lockPID(home)
}

func lockPID(home string) int {
	b, err := os.ReadFile(PathsFor(home).Lock)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

// Start brings a daemon up for home and waits for it to answer. A service that is
// loaded for this home starts it, so that it stays the service's. Otherwise it is
// started in the background from exe.
func Start(ctx context.Context, home, userHome, exe string) error {
	svc, ok := FindService(userHome, home)
	if !ok || !svc.Loaded() || svc.Start() != nil {
		if err := Autostart(home, exe); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	for !Ready(home) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("daemon: it didn't answer within %s; see %s", startWait, PathsFor(home).Log)
		case <-time.After(20 * time.Millisecond):
		}
	}
	return nil
}

// tagged is a version omni's build gives itself: a tag, then either the tag's own
// pre-release or how far past it the build is, as git describe writes it.
var tagged = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-(.+))?$`)

var described = regexp.MustCompile(`^(?:(\d+)-g[0-9a-f]+(?:-dirty)?|dirty)$`)

// Older reports whether version a is from before version b. It is false when they
// can't be put in order, such as for a build from source with no tag.
func Older(a, b string) bool {
	x, ok := versionKey(a)
	if !ok {
		return false
	}
	y, ok := versionKey(b)
	if !ok {
		return false
	}
	return slices.Compare(x[:], y[:]) < 0
}

// versionKey is major, minor, patch, then where a build stands by its tag: before it
// (a pre-release), at it, or the commits past it.
func versionKey(v string) ([5]int, bool) {
	var k [5]int
	m := tagged.FindStringSubmatch(v)
	if m == nil {
		return k, false
	}
	for i := range 3 {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return k, false
		}
		k[i] = n
	}
	switch d := described.FindStringSubmatch(m[4]); {
	case m[4] == "":
	case d != nil:
		k[3] = 1
		k[4], _ = strconv.Atoi(d[1])
	default:
		k[3] = -1
	}
	return k, true
}
