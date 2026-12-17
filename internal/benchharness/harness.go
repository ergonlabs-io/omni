package benchharness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Where a harness's files go in a container. omni's sandbox doesn't expose
// /var/lib to commands, so an agent can't read a session's own log or config.
const (
	benchDir = "/var/lib/omni-bench"
	benchBin = benchDir + "/omni-bench"
	omniBin  = benchDir + "/omni"
	omniHome = benchDir + "/home"
)

// relayAddr is where a harness finds the model, inside its container.
var relayAddr = "127.0.0.1:18080"

// Version strings a report quotes. Changing one changes what's being measured.
const (
	BubblewrapVersion = "0.13.1"
	RipgrepVersion    = "15.2.0"
	OpencodeVersion   = "1.19.5"
)

// Payload is one file a harness needs in the container.
type Payload struct {
	Src, Dst string
}

// Stage is what a harness has to work with, in a running container.
type Stage struct {
	Engine    Engine
	Container string
	Model     string
	// ModelURL reaches the gate from inside the container.
	ModelURL string
	WorkDir  string
	// Scratch is a directory on this machine for files to copy in.
	Scratch string
	Log     *bytes.Buffer
	Task    *Task
}

// AgentEnd is how an agent stopped, in its harness's words.
type AgentEnd struct {
	Exit int    `json:"exit"`
	Code string `json:"code,omitempty"`
	// Detail is what a harness's driver reported of the run, as JSON, such as a
	// stream run's StreamOutcome.
	Detail json.RawMessage `json:"detail,omitempty"`
}

// Harness adapts one coding agent to the runner.
type Harness interface {
	Name() string
	// Version pins what's being measured.
	Version() string
	// UsesModel is false for the controls, which have no model behind them.
	UsesModel() bool
	// Payload lists the files to copy in, for an image of this architecture.
	Payload(arch string, b *Binaries) ([]Payload, error)
	// SecurityOpts are what the harness needs of Docker. Empty is best.
	SecurityOpts() []string
	// Start gets the harness ready, before the clock starts.
	Start(ctx context.Context, s *Stage) error
	// Run does the task. It returns when the agent stops or ctx ends.
	Run(ctx context.Context, s *Stage) (AgentEnd, error)
	// Traces are paths in the container worth keeping with a run.
	Traces() []string
	// Residue are the harness's own paths: not the agent's work, and gone before
	// the tests run.
	Residue() []string
}

// Native is omni's own loop, as it ships: the daemon, the sandbox and the real
// client protocol. Only the person is missing, so every approval is allowed. That
// is safe here because the container is disposable, holds nothing, and has no
// network to escalate to.
type Native struct {
	// Commit is the omni commit the binaries were built from.
	Commit string
	// SystemTools says the image has its own bubblewrap and ripgrep, as a fixture
	// does. Nothing is copied in for them.
	SystemTools bool
}

// nativeConfig is the omni.conf of a run. A backend at loopback with no key is
// the only way a native session can run at all until the sandbox is reviewed. omni's
// browser is on by default, so a run that isn't the browser's turns it off, as the
// runs were before it was.
const nativeConfig = `[backends.bench]
base_url = %q
api_style = "anthropic"
model = %q

[native]
backend = "bench"
first_party_servers = []
`

func (n Native) Name() string    { return "omni-native" }
func (n Native) Version() string { return n.Commit }
func (n Native) UsesModel() bool { return true }

// SecurityOpts implements [Harness]. bubblewrap can't make its namespaces without
// these. It is what `make test-sandbox-linux` runs with too.
func (Native) SecurityOpts() []string {
	return []string{"seccomp=unconfined", "apparmor=unconfined", "systempaths=unconfined"}
}

// Payload implements [Harness].
func (n Native) Payload(arch string, b *Binaries) ([]Payload, error) {
	omni, err := b.Omni(arch)
	if err != nil {
		return nil, err
	}
	if n.SystemTools {
		return []Payload{{omni, omniBin}}, nil
	}
	bwrap, rg, err := b.Tools(arch)
	if err != nil {
		return nil, err
	}
	return []Payload{{omni, omniBin}, {bwrap, "/usr/bin/bwrap"}, {rg, "/usr/local/bin/rg"}}, nil
}

// Start implements [Harness].
func (n Native) Start(ctx context.Context, s *Stage) error {
	conf := filepath.Join(s.Scratch, "omni.conf")
	text := fmt.Sprintf(nativeConfig, s.ModelURL, s.Model)
	if err := os.WriteFile(conf, []byte(text), 0o644); err != nil {
		return err
	}
	if err := mustExec(ctx, s, "mkdir", "-p", omniHome); err != nil {
		return err
	}
	if err := s.Engine.CopyIn(ctx, s.Container, conf, omniHome+"/omni.conf"); err != nil {
		return err
	}
	_, err := s.Engine.Exec(ctx, s.Container, ExecSpec{
		// The daemon's own log goes into the home, which is traced, so a session that
		// fails to start can be told from the daemon's side.
		Argv: []string{"sh", "-c", "exec " + omniBin + " serve > " + omniHome + "/serve.log 2>&1"}, Env: []string{"OMNI_HOME=" + omniHome}, Detach: true})
	return err
}

// Run implements [Harness].
func (n Native) Run(ctx context.Context, s *Stage) (AgentEnd, error) {
	var out bytes.Buffer
	exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{
		Argv:   []string{benchBin, "drive", "--model", s.Model},
		Dir:    s.WorkDir,
		Env:    []string{"OMNI_HOME=" + omniHome},
		Stdin:  strings.NewReader(s.Task.Instruction),
		Stdout: &out,
		Stderr: s.Log,
	})
	end := AgentEnd{Exit: exit}
	if err != nil {
		return end, err
	}
	var d DriveResult
	if json.Unmarshal(out.Bytes(), &d) == nil {
		end.Code = d.End
	}
	return end, nil
}

// Traces implements [Harness]. The session's own log is the raw trace a failure
// gets triaged from.
func (Native) Traces() []string { return []string{omniHome} }

// Residue implements [Harness].
func (n Native) Residue() []string {
	if n.SystemTools {
		return []string{benchDir}
	}
	return []string{benchDir, "/usr/bin/bwrap", "/usr/local/bin/rg"}
}

// Opencode is opencode at a pinned version, with its traffic through the same
// gate. It runs on the model's OpenAI-style endpoint, which is how opencode talks
// to a local model.
type Opencode struct{}

const opencodeBin = benchDir + "/opencode"

func (Opencode) Name() string           { return "opencode" }
func (Opencode) Version() string        { return OpencodeVersion }
func (Opencode) UsesModel() bool        { return true }
func (Opencode) SecurityOpts() []string { return nil }

// Payload implements [Harness].
func (Opencode) Payload(arch string, b *Binaries) ([]Payload, error) {
	bin, err := b.Opencode(arch)
	if err != nil {
		return nil, err
	}
	// ripgrep too, from the same pinned build omni gets: opencode looks for rg on PATH
	// and otherwise downloads one, which a container with no network can't, so without
	// it opencode would search with less than omni does.
	_, rg, err := b.Tools(arch)
	if err != nil {
		return nil, err
	}
	return []Payload{{bin, opencodeBin}, {rg, "/usr/local/bin/rg"}}, nil
}

// opencodeConfig points opencode at the gate and nowhere else, with sharing and
// updates off. The container has no network anyway, so this is for quiet.
func opencodeConfig(model, url string) ([]byte, error) {
	type obj = map[string]any
	return json.MarshalIndent(obj{
		"$schema":    "https://opencode.ai/config.json",
		"autoupdate": false,
		"share":      "disabled",
		"model":      "bench/" + model,
		"permission": obj{"*": "allow"},
		"provider": obj{"bench": obj{
			"npm":     "@ai-sdk/openai-compatible",
			"name":    "bench",
			"options": obj{"baseURL": url + "/v1", "apiKey": "none"},
			"models":  obj{model: obj{"name": model, "tool_call": true}},
		}},
	}, "", "  ")
}

// Start implements [Harness].
func (Opencode) Start(ctx context.Context, s *Stage) error {
	conf, err := opencodeConfig(s.Model, s.ModelURL)
	if err != nil {
		return err
	}
	path := filepath.Join(s.Scratch, "opencode.json")
	if err := os.WriteFile(path, conf, 0o644); err != nil {
		return err
	}
	return s.Engine.CopyIn(ctx, s.Container, path, benchDir+"/opencode.json")
}

// Run implements [Harness].
func (Opencode) Run(ctx context.Context, s *Stage) (AgentEnd, error) {
	exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{
		Argv: []string{opencodeBin, "run", "--model", "bench/" + s.Model, s.Task.Instruction},
		Dir:  s.WorkDir,
		Env: []string{"OPENCODE_CONFIG=" + benchDir + "/opencode.json",
			"OPENCODE_DISABLE_AUTOUPDATE=1", "OPENCODE_DISABLE_LSP_DOWNLOAD=1"},
		Stdout: s.Log,
		Stderr: s.Log,
	})
	return AgentEnd{Exit: exit, Code: "exit " + strconv.Itoa(exit)}, err
}

func (Opencode) Traces() []string { return nil }
func (Opencode) Residue() []string {
	return []string{benchDir, "/usr/local/bin/rg", "/root/.local/share/opencode"}
}

// Null does nothing. Its run must fail, or the task is passing on an empty
// container and proves nothing.
type Null struct{}

func (Null) Name() string                                 { return "control-null" }
func (Null) Version() string                              { return "1" }
func (Null) UsesModel() bool                              { return false }
func (Null) Payload(string, *Binaries) ([]Payload, error) { return nil, nil }
func (Null) SecurityOpts() []string                       { return nil }
func (Null) Start(context.Context, *Stage) error          { return nil }
func (Null) Traces() []string                             { return nil }
func (Null) Residue() []string                            { return nil }
func (Null) Run(context.Context, *Stage) (AgentEnd, error) {
	return AgentEnd{Code: "no-op"}, nil
}

// Oracle runs the task's reference solution with no network, the way an agent
// would have to. Its run must pass, or the task can't be done under these rules.
type Oracle struct{}

func (Oracle) Name() string                                 { return "control-oracle" }
func (Oracle) Version() string                              { return "1" }
func (Oracle) UsesModel() bool                              { return false }
func (Oracle) Payload(string, *Binaries) ([]Payload, error) { return nil, nil }
func (Oracle) SecurityOpts() []string                       { return nil }
func (Oracle) Traces() []string                             { return nil }
func (Oracle) Residue() []string                            { return []string{benchDir} }

// Start implements [Harness].
func (Oracle) Start(ctx context.Context, s *Stage) error {
	if err := mustExec(ctx, s, "mkdir", "-p", benchDir); err != nil {
		return err
	}
	return s.Engine.CopyIn(ctx, s.Container, filepath.Join(s.Task.Dir, "solution")+"/.", benchDir+"/solution")
}

// Run implements [Harness].
func (Oracle) Run(ctx context.Context, s *Stage) (AgentEnd, error) {
	exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{
		Argv: []string{"bash", benchDir + "/solution/solve.sh"}, Dir: s.WorkDir, Stdout: s.Log, Stderr: s.Log})
	return AgentEnd{Exit: exit, Code: "solve.sh exit " + strconv.Itoa(exit)}, err
}

// mustExec runs a command that has to work.
func mustExec(ctx context.Context, s *Stage, argv ...string) error {
	var out bytes.Buffer
	exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{Argv: argv, Stdout: &out, Stderr: &out})
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("benchharness: %s exited %d: %s", strings.Join(argv, " "), exit, tail(out.String(), 300))
	}
	return nil
}
