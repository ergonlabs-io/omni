package daemon

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/project"
)

// browserName is the server a pane shows.
const browserName = firstparty.Prefix + "browser"

// devServerCache is how long a look for dev servers is good for.
const devServerCache = 4 * time.Second

// lsofTimeout bounds one look at what's listening.
const lsofTimeout = 3 * time.Second

// Panes are the desktop app's browser panes, as the daemon serves them. A
// pane watches its session's project browser, under the same enablement as that
// session's runs: one on a hosted model needs the real-model level, as its agent does.
type Panes struct {
	launcher *firstparty.Launcher
	native   *Native
	projects *project.Store

	mu    sync.Mutex
	found map[event.ProjectID]devLook
}

type devLook struct {
	at      time.Time
	servers []api.DevServer
}

var _ api.Browsers = (*Panes)(nil)

// NewPanes serves panes from the daemon's launcher. native says which sessions run on
// a hosted model, and may be nil.
func NewPanes(l *firstparty.Launcher, native *Native, projects *project.Store) *Panes {
	return &Panes{launcher: l, native: native, projects: projects, found: map[event.ProjectID]devLook{}}
}

// View implements api.Browsers.
func (p *Panes) View(_ context.Context, meta event.SessionMeta) (api.BrowserView, error) {
	if p.launcher == nil {
		return nil, fmt.Errorf("this daemon has no browser")
	}
	// A wrapped session's pane stays without one, even when its launch offered the
	// browser: the pane is asked about the session's record, which can't say so.
	l := withoutBrowser(p.launcher.ForSession(meta.ProjectID, meta.ID), meta, false)
	if p.realModel(meta) {
		l = l.OnRealModel()
	}
	return l.View(browserName)
}

// realModel says a native session's runs are on a hosted model, which needs that
// level of enablement as well as the browser's own.
func (p *Panes) realModel(meta event.SessionMeta) bool {
	if p.native == nil || p.native.Provider == nil || meta.Kind != event.SessionKind("native") {
		return false
	}
	// The run's own answer, so the pane and the run never disagree: an added key is
	// a hosted model as much as the override is. One that can't be told (no model, a
	// key since removed, config that won't load) is taken as hosted: the pane has no
	// way to say it isn't, and the level is the one that stays closed.
	_, _, reach, err := p.native.resolve(api.NativeSession{Meta: meta})
	return err != nil || reach.Hosted
}

// DevServers implements api.Browsers: what listens on a loopback port, from a
// process working in one of the project's folders.
func (p *Panes) DevServers(ctx context.Context, meta event.SessionMeta) []api.DevServer {
	p.mu.Lock()
	if look, ok := p.found[meta.ProjectID]; ok && time.Since(look.at) < devServerCache {
		p.mu.Unlock()
		return look.servers
	}
	p.mu.Unlock()
	var folders []string
	if p.projects != nil && meta.ProjectID != "" {
		if prj, err := p.projects.Get(meta.ProjectID); err == nil {
			for _, f := range prj.Folders {
				folders = append(folders, f.Path)
			}
		}
	}
	for _, f := range meta.Folders {
		folders = append(folders, f.Path)
	}
	servers := devServers(ctx, folders)
	p.mu.Lock()
	p.found[meta.ProjectID] = devLook{at: time.Now(), servers: servers}
	p.mu.Unlock()
	return servers
}

// devServers finds servers listening on loopback, or on every address, whose process
// works in one of folders. It uses lsof, and finds none where that isn't there.
func devServers(ctx context.Context, folders []string) []api.DevServer {
	if len(folders) == 0 {
		return nil
	}
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, lsofTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, lsof, "-nP", "-iTCP", "-sTCP:LISTEN", "-Fpcn").Output()
	if err != nil && len(out) == 0 {
		return nil
	}
	type listener struct {
		pid  int
		name string
		port int
	}
	var found []listener
	var pid int
	var name string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(line[1:])
			name = ""
		case 'c':
			name = line[1:]
		case 'n':
			host, port, err := net.SplitHostPort(line[1:])
			if err != nil || pid == os.Getpid() {
				continue
			}
			n, err := strconv.Atoi(port)
			if err != nil || !reachable(host) {
				continue
			}
			found = append(found, listener{pid, name, n})
		}
	}
	if len(found) == 0 {
		return nil
	}
	pids := map[int]bool{}
	var list []string
	for _, l := range found {
		if !pids[l.pid] {
			pids[l.pid] = true
			list = append(list, strconv.Itoa(l.pid))
		}
	}
	out, _ = exec.CommandContext(ctx, lsof, "-a", "-d", "cwd", "-p", strings.Join(list, ","), "-Fpn").Output()
	cwd := map[int]string{}
	sc = bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(line[1:])
		case 'n':
			cwd[pid] = line[1:]
		}
	}
	var servers []api.DevServer
	seen := map[int]bool{}
	for _, l := range found {
		dir, ok := cwd[l.pid]
		if !ok || seen[l.port] || !within(dir, folders) {
			continue
		}
		seen[l.port] = true
		servers = append(servers, api.DevServer{URL: "http://localhost:" + strconv.Itoa(l.port), Port: l.port, Name: l.name})
	}
	slices.SortFunc(servers, func(a, b api.DevServer) int { return a.Port - b.Port })
	return servers
}

// reachable is a listening address the browser can reach at localhost.
func reachable(host string) bool {
	switch host {
	case "*", "127.0.0.1", "::1", "0.0.0.0", "::", "localhost":
		return true
	}
	return false
}

// within says dir is one of folders or inside one.
func within(dir string, folders []string) bool {
	for _, f := range folders {
		if f == "" {
			continue
		}
		rel, err := filepath.Rel(f, dir)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return true
		}
	}
	return false
}
