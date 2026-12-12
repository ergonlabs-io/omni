package benchharness

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeEngine is containers made of directories, so the whole path can run with no
// Docker. A command in a "container" sees $ROOT where a real one sees /.
type fakeEngine struct {
	t    *testing.T
	base string // what every image holds
	dir  string

	mu     sync.Mutex
	next   int
	roots  map[string]string
	images map[string]string
	specs  []Spec
	live   map[string]bool
}

func newFakeEngine(t *testing.T, base string) *fakeEngine {
	return &fakeEngine{t: t, base: base, dir: t.TempDir(), roots: map[string]string{},
		images: map[string]string{"image": base}, live: map[string]bool{}}
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	if out, err := exec.Command("cp", "-R", from+"/.", to).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v: %s", err, out)
	}
}

func (f *fakeEngine) Create(_ context.Context, s Spec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	id := fmt.Sprintf("c%d", f.next)
	root := filepath.Join(f.dir, id)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	copyDir(f.t, f.images[s.Image], root)
	f.roots[id] = root
	f.specs = append(f.specs, s)
	f.live[id] = true
	return id, nil
}

func (f *fakeEngine) root(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.roots[id]
}

func (f *fakeEngine) Start(context.Context, string) error { return nil }
func (f *fakeEngine) Stop(context.Context, string) error  { return nil }

func (f *fakeEngine) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.live, id)
	return nil
}

func (f *fakeEngine) Exec(ctx context.Context, id string, e ExecSpec) (int, error) {
	root := f.root(id)
	switch {
	case e.Argv[0] == benchBin:
		ln, err := net.Listen("tcp", relayAddr)
		if err != nil {
			return 0, err
		}
		fmt.Fprintln(e.Stderr, "listening")
		go func() {
			<-ctx.Done()
			ln.Close()
		}()
		return 0, Listen(ln, e.Stdin, e.Stdout)
	case e.Argv[0] == "rm":
		for _, p := range e.Argv[2:] {
			if err := os.RemoveAll(root + p); err != nil {
				return 1, err
			}
		}
		return 0, nil
	case e.Argv[0] == "mkdir":
		for _, p := range e.Argv[2:] {
			if err := os.MkdirAll(root+p, 0o755); err != nil {
				return 1, err
			}
		}
		return 0, nil
	case e.Argv[0] == "sh" && len(e.Argv) == 3 && e.Argv[1] == "-c":
		// A task's setup command, with the container's root in $ROOT.
		cmd := exec.CommandContext(ctx, "sh", "-c", e.Argv[2])
		cmd.Dir = root + e.Dir
		cmd.Env = append(os.Environ(), "ROOT="+root, "RAN_AS="+e.User)
		cmd.Stdout, cmd.Stderr = e.Stdout, e.Stderr
		if err := cmd.Run(); err != nil {
			return 1, nil
		}
		return 0, nil
	case e.Argv[0] == "bash":
		cmd := exec.CommandContext(ctx, "bash", root+e.Argv[1])
		cmd.Dir = root + e.Dir
		cmd.Env = append(os.Environ(), "ROOT="+root)
		cmd.Stdout, cmd.Stderr = e.Stdout, e.Stderr
		return 0, cmd.Run()
	}
	return 1, fmt.Errorf("fake: no command %v", e.Argv)
}

func (f *fakeEngine) CopyIn(_ context.Context, id, src, dst string) error {
	root := f.root(id)
	if strings.HasSuffix(src, "/.") {
		copyDir(f.t, strings.TrimSuffix(src, "/."), root+dst)
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(root+dst, data, 0o755)
}

func (f *fakeEngine) Archive(_ context.Context, id, path string) (io.ReadCloser, error) {
	root := f.root(id)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	name := filepath.Base(path)
	src := root + path
	if _, err := os.Stat(src); err != nil {
		return nil, err
	}
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if err := tw.WriteHeader(&tar.Header{Name: filepath.Join(name, rel), Size: int64(len(data)), Mode: 0o644, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	tw.Close()
	return io.NopCloser(&buf), nil
}

// Diff walks the root against the base image.
func (f *fakeEngine) Diff(_ context.Context, id string) ([]Change, error) {
	root := f.root(id)
	var out []Change
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, root)
		if _, err := os.Stat(f.base + rel); err != nil {
			out = append(out, Change{"A", rel})
		}
		return nil
	})
	return out, err
}

func (f *fakeEngine) Commit(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := "commit-" + id
	f.images[name] = f.roots[id]
	return name, nil
}

func (f *fakeEngine) RemoveImage(context.Context, string) error { return nil }
func (f *fakeEngine) Build(context.Context, string, string, string) error {
	return nil
}

func (f *fakeEngine) Inspect(context.Context, string) (ImageInfo, error) {
	return ImageInfo{ID: "image", WorkDir: "/app", Arch: "arm64"}, nil
}

// miniAgent is a harness made for tests: a loop that asks the model through the
// relay and runs whatever bash it says, in the container's directory. It sees only
// what a real harness does.
type miniAgent struct {
	engine *fakeEngine
	key    string // sent as a credential, which the gate has to drop
	model  string
	// during runs inside the agent's turn, to look at what it could see.
	during func(root string)
}

func (m *miniAgent) Name() string                                 { return "mini" }
func (m *miniAgent) Version() string                              { return "1" }
func (m *miniAgent) UsesModel() bool                              { return true }
func (m *miniAgent) Payload(string, *Binaries) ([]Payload, error) { return nil, nil }
func (m *miniAgent) SecurityOpts() []string                       { return nil }
func (m *miniAgent) Start(context.Context, *Stage) error          { return nil }
func (m *miniAgent) Traces() []string                             { return nil }
func (m *miniAgent) Residue() []string                            { return []string{benchDir} }

func (m *miniAgent) Run(ctx context.Context, s *Stage) (AgentEnd, error) {
	root := m.engine.root(s.Container)
	if m.during != nil {
		m.during(root)
	}
	model := s.Model
	if m.model != "" {
		model = m.model
	}
	type msg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	msgs := []msg{{"user", s.Task.Instruction}}
	for turn := 0; turn < 10; turn++ {
		body, _ := json.Marshal(map[string]any{"model": model, "stream": true, "max_tokens": 100, "messages": msgs})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.ModelURL+"/v1/messages", bytes.NewReader(body))
		if err != nil {
			return AgentEnd{}, err
		}
		if m.key != "" {
			req.Header.Set("X-Api-Key", m.key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return AgentEnd{}, err
		}
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return AgentEnd{Code: "refused"}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, b)
		}
		var command, stop string
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}
			var ev struct {
				Delta struct {
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
				} `json:"delta"`
			}
			if json.Unmarshal([]byte(data), &ev) != nil {
				continue
			}
			if ev.Delta.PartialJSON != "" {
				var in struct {
					Command string `json:"command"`
				}
				_ = json.Unmarshal([]byte(ev.Delta.PartialJSON), &in)
				command = in.Command
			}
			if ev.Delta.StopReason != "" {
				stop = ev.Delta.StopReason
			}
		}
		resp.Body.Close()
		if stop != "tool_use" {
			return AgentEnd{Code: "end_turn"}, nil
		}
		cmd := exec.CommandContext(ctx, "bash", "-c", command)
		cmd.Dir = root + s.WorkDir
		cmd.Env = append(os.Environ(), "ROOT="+root)
		if out, err := cmd.CombinedOutput(); err != nil {
			return AgentEnd{}, fmt.Errorf("agent command: %v: %s", err, out)
		}
		msgs = append(msgs, msg{"assistant", "ran it"}, msg{"user", "ok"})
	}
	return AgentEnd{Code: "too many turns"}, nil
}
