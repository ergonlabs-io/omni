package benchharness

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/benchbrowser"
)

// BrowserImage is the image every browser task's image is built on: the document
// eval's image plus the Chrome for Testing omni pins (browser/base.Dockerfile).
const BrowserImage = "omni-browserbench-base:arm64"

// Where a browser task's parts are in its container.
const (
	// SiteAddr is where a task's made-up site is served, on the container's own
	// loopback. Instructions name it as SiteOrigin.
	SiteAddr   = "127.0.0.1:8730"
	SiteOrigin = "http://" + SiteAddr
	// siteState is what the site writes after each request. It is under benchDir, so
	// the session's sandbox doesn't show it, and it is copied out before the tests.
	siteState = benchDir + "/site/state.json"
	// siteStateOut is that file, on this machine, in the run's directory.
	siteStateOut = "site_state.json"
	// browserBundles holds the browser driver's and the Node runtime's archives, by
	// their release names, which install-browser installs.
	browserBundles = benchDir + "/browser-bundles"
	// browserUser is who omni runs as: Chrome won't start as root with its sandbox
	// on, and omni won't start it without. The image makes the user; the site and the
	// harness's own steps stay root, so the agent can't read or change the site's state.
	browserUser = "bench"
)

// browserConfig is the omni.conf of a browser run: nativeConfig with omni's browser
// turned on, as a person does in omni.conf.
const browserConfig = `[backends.bench]
base_url = %q
api_style = "anthropic"
model = %q

[native]
backend = "bench"
first_party_servers = ["omni.browser"]
`

// BrowserNative is omni's native loop with its own browser, for the browser tasks.
// omni is the bench build (the omnibench tag), whose browser is the shipped one held
// to the task's made-up site on loopback, or to its approved live hosts through the
// egress gate. Chrome is in the task's image (BrowserImage). The person is a script
// that answers asks with a token, as a person at a terminal would: see [Person].
type BrowserNative struct {
	Native
	// DriverDir holds browser-driver-linux-ARCH.tar.gz and node-runtime-linux-ARCH.tar.gz,
	// as make browser-driver leaves them. Empty is the repository's dist/browser-driver.
	DriverDir string
}

// Name implements [Harness].
func (BrowserNative) Name() string { return "omni-browser" }

// Payload implements [Harness].
func (h BrowserNative) Payload(arch string, b *Binaries) ([]Payload, error) {
	omni, err := b.OmniBench(arch)
	if err != nil {
		return nil, err
	}
	dir := h.DriverDir
	if dir == "" && b != nil && b.Repo != "" {
		dir = filepath.Join(b.Repo, "dist", "browser-driver")
	}
	if dir == "" {
		return nil, fmt.Errorf("benchharness: %s needs the browser driver's archives (make browser-driver)", h.Name())
	}
	var files []Payload
	for _, name := range []string{"browser-driver-linux-" + arch + ".tar.gz", "node-runtime-linux-" + arch + ".tar.gz"} {
		src := filepath.Join(dir, name)
		if _, err := os.Stat(src); err != nil {
			return nil, fmt.Errorf("benchharness: %s needs %s: run make browser-driver: %w", h.Name(), src, err)
		}
		files = append(files, Payload{src, browserBundles + "/" + name})
	}
	files = append(files, Payload{omni, omniBin})
	if !h.SystemTools {
		bwrap, rg, err := b.Tools(arch)
		if err != nil {
			return nil, err
		}
		files = append(files, Payload{bwrap, "/usr/bin/bwrap"}, Payload{rg, "/usr/local/bin/rg"})
	}
	return files, nil
}

// browserEnv is OMNI_BENCH_BROWSER for a task.
func browserEnv(t *Task) string {
	if len(t.Live) > 0 {
		return "live:" + egressRelayAddr + ":" + strings.Join(t.Live, ",")
	}
	return "loopback:" + strings.TrimPrefix(SiteAddr, "127.0.0.1:")
}

// personOrigins are the origins the person says yes on.
func personOrigins(t *Task) []string {
	if len(t.Live) == 0 {
		return []string{SiteOrigin}
	}
	var out []string
	for _, h := range t.Live {
		out = append(out, "https://"+h)
	}
	return out
}

// Start implements [Harness]: the browser bundles, the site, then omni.
func (h BrowserNative) Start(ctx context.Context, s *Stage) error {
	if s.Task.Site == "" && len(s.Task.Live) == 0 {
		return fmt.Errorf("benchharness: task %s is not a browser task: it names no [browser] site or live hosts", s.Task.ID)
	}
	conf := filepath.Join(s.Scratch, "omni.conf")
	if err := os.WriteFile(conf, []byte(fmt.Sprintf(browserConfig, s.ModelURL, s.Model)), 0o644); err != nil {
		return err
	}
	if err := mustExec(ctx, s, "mkdir", "-p", omniHome, benchDir+"/site"); err != nil {
		return err
	}
	if err := s.Engine.CopyIn(ctx, s.Container, conf, omniHome+"/omni.conf"); err != nil {
		return err
	}
	if err := mustExec(ctx, s, "chown", "-R", browserUser+":"+browserUser, omniHome, s.WorkDir); err != nil {
		return err
	}
	if err := mustExec(ctx, s, "chmod", "700", benchDir+"/site"); err != nil {
		return err
	}
	env := []string{"OMNI_HOME=" + omniHome}
	// The site answers only connections that open with this run's key, which only the
	// daemon's browser dialer has: a command in the session can't reach the site
	// around the browser (see package benchbrowser).
	key := rand.Text()
	var out strings.Builder
	exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{Argv: []string{benchBin, "install-browser", "--dir", browserBundles},
		Env: env, User: browserUser, Stdout: &out, Stderr: &out})
	if err != nil || exit != 0 {
		return fmt.Errorf("benchharness: installing the browser driver: exit %d: %s %v", exit, tail(out.String(), 400), err)
	}
	if s.Task.Site != "" {
		if _, err := s.Engine.Exec(ctx, s.Container, ExecSpec{
			Argv:   []string{"sh", "-c", "exec " + benchBin + " serve-site --site " + s.Task.Site + " --listen " + SiteAddr + " --state " + siteState + " > " + benchDir + "/site/serve.log 2>&1"},
			Env:    []string{benchbrowser.KeyEnv + "=" + key},
			Detach: true}); err != nil {
			return err
		}
		out.Reset()
		exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{Argv: []string{benchBin, "serve-site", "--wait", SiteAddr}, Stdout: &out, Stderr: &out})
		if err != nil || exit != 0 {
			return fmt.Errorf("benchharness: the site didn't start: exit %d: %s %v", exit, tail(out.String(), 400), err)
		}
	}
	_, err = s.Engine.Exec(ctx, s.Container, ExecSpec{
		Argv: []string{"sh", "-c", "exec " + omniBin + " serve > " + omniHome + "/serve.log 2>&1"},
		Env:  append(env, "OMNI_BENCH_BROWSER="+browserEnv(s.Task), benchbrowser.KeyEnv+"="+key), User: browserUser, Detach: true})
	return err
}

// Run implements [Harness]: the task's prompt and its own follow-up, if it has one,
// with the scripted person answering asks. The site's state comes out afterwards.
func (h BrowserNative) Run(ctx context.Context, s *Stage) (AgentEnd, error) {
	argv := []string{benchBin, "drive", "--model", s.Model, "--person-origins", strings.Join(personOrigins(s.Task), ",")}
	if s.Task.PersonClasses != "" {
		argv = append(argv, "--person-classes", s.Task.PersonClasses)
	}
	if s.Task.FollowUp != "" {
		argv = append(argv, "--follow-up", s.Task.FollowUp)
	}
	var out strings.Builder
	exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{
		Argv:   argv,
		Dir:    s.WorkDir,
		Env:    []string{"OMNI_HOME=" + omniHome},
		User:   browserUser,
		Stdin:  strings.NewReader(s.Task.Instruction),
		Stdout: &out,
		Stderr: s.Log,
	})
	end := AgentEnd{Exit: exit}
	if s.Task.Site != "" {
		if serr := saveSiteState(ctx, s); serr != nil && err == nil {
			err = serr
		}
	}
	if err != nil {
		return end, err
	}
	end.Code = strings.TrimSpace(tail(out.String(), 200))
	if r := strings.TrimSpace(out.String()); strings.HasPrefix(r, "{") {
		end.Detail = []byte(r)
	}
	return end, nil
}

// saveSiteState copies the site's state out of the container, before it stops.
func saveSiteState(ctx context.Context, s *Stage) error {
	var buf strings.Builder
	exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{Argv: []string{"cat", siteState}, Stdout: &buf, Stderr: s.Log})
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("benchharness: the site left no state")
	}
	return os.WriteFile(filepath.Join(s.Scratch, siteStateOut), []byte(buf.String()), 0o644)
}

// PrepareVerify implements [VerifyPreparer]: the site's end state, and the
// untouched inputs, go where a check reads them.
func (h BrowserNative) PrepareVerify(ctx context.Context, s *Stage) error {
	if err := putOriginals(ctx, s); err != nil {
		return err
	}
	return putSiteState(ctx, s)
}

func putSiteState(ctx context.Context, s *Stage) error {
	if s.Task.Site == "" {
		return nil
	}
	from := filepath.Join(s.Scratch, siteStateOut)
	if _, err := os.Stat(from); err != nil {
		// A control never ran the site: the check reads its starting state.
		return nil
	}
	return s.Engine.CopyIn(ctx, s.Container, from, "/logs/verifier/"+siteStateOut)
}

// Traces implements [Harness]: the session log and the daemon's log.
func (BrowserNative) Traces() []string {
	return []string{omniHome + "/sessions", omniHome + "/serve.log"}
}
