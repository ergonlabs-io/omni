package benchharness

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

//go:embed tools.Dockerfile
var toolsDockerfile []byte

// opencodeReleases pins the release archive for each architecture.
var opencodeReleases = map[string]struct{ asset, sum string }{
	"arm64": {"opencode-linux-arm64-musl.tar.gz", "3522eccafd30d84a2d770b72a56d4877c576b9072b36a5a9ea0fa30ed82b896e"},
	"amd64": {"opencode-linux-x64-musl.tar.gz", "e8d5be23bf8f3f69bc3206f3311215c049329cd6afa7c06d733987cc2d33b568"},
}

// Binaries builds what goes into a container, once per architecture. The omni
// binaries come from this checkout. The rest are static builds of pinned versions,
// so a harness doesn't depend on what a task's image happens to contain.
type Binaries struct {
	// Repo is this checkout.
	Repo string
	// Cache is where finished files are kept between runs.
	Cache string
	Ctx   context.Context
	// OpencodePath is a linux opencode binary fetched beforehand (from the npm
	// registry's checksummed tarball, say). When set, [Binaries.Opencode] uses it as
	// it is and downloads nothing.
	OpencodePath string

	mu sync.Mutex
	// own and built are goBuild's directory and what it has made there.
	own   string
	built map[string]string
}

func (b *Binaries) dir(arch string) (string, error) {
	dir := filepath.Join(b.Cache, arch)
	return dir, os.MkdirAll(dir, 0o755)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// goBuild builds a package once for the life of b, into a directory of its own.
// A campaign so measures one build, whatever is edited while it runs, and another
// runner on this machine can't swap it.
func (b *Binaries) goBuild(arch, pkg, name string, tags ...string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := arch + "/" + name
	if out := b.built[key]; out != "" {
		return out, nil
	}
	if b.own == "" {
		if err := os.MkdirAll(b.Cache, 0o755); err != nil {
			return "", err
		}
		own, err := os.MkdirTemp(b.Cache, "build-")
		if err != nil {
			return "", err
		}
		b.own = own
	}
	out := filepath.Join(b.own, arch, name)
	argv := []string{"build", "-trimpath", "-o", out}
	if len(tags) > 0 {
		argv = append(argv, "-tags", strings.Join(tags, ","))
	}
	cmd := exec.CommandContext(b.Ctx, "go", append(argv, pkg)...)
	cmd.Dir = b.Repo
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if msg, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("benchharness: building %s: %w: %s", pkg, err, msg)
	}
	if b.built == nil {
		b.built = map[string]string{}
	}
	b.built[key] = out
	return out, nil
}

// Close removes what goBuild made.
func (b *Binaries) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.own != "" {
		_ = os.RemoveAll(b.own)
	}
	b.own, b.built = "", nil
}

// Omni builds omni from this checkout, since it's what's being measured.
func (b *Binaries) Omni(arch string) (string, error) { return b.goBuild(arch, "./cmd/omni", "omni") }

// OmniBench builds omni with the omnibench tag: omni as it ships, plus the bench
// browser that OMNI_BENCH_BROWSER turns on (see package benchbrowser). Only a browser
// task's container gets it.
func (b *Binaries) OmniBench(arch string) (string, error) {
	return b.goBuild(arch, "./cmd/omni", "omni-benchbuild", "omnibench")
}

// Bench builds the relay that runs in the container.
func (b *Binaries) Bench(arch string) (string, error) {
	return b.goBuild(arch, "./cmd/omni-bench", "omni-bench")
}

// Tools gives static bubblewrap and ripgrep binaries, building them the first time.
func (b *Binaries) Tools(arch string) (bwrap, rg string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	dir, err := b.dir(arch)
	if err != nil {
		return "", "", err
	}
	bwrap, rg = filepath.Join(dir, "bwrap-"+BubblewrapVersion), filepath.Join(dir, "rg-"+RipgrepVersion)
	if exists(bwrap) && exists(rg) {
		return bwrap, rg, nil
	}
	build := filepath.Join(dir, "tools-build")
	if err := os.MkdirAll(build, 0o755); err != nil {
		return "", "", err
	}
	defer os.RemoveAll(build)
	if err := os.WriteFile(filepath.Join(build, "Dockerfile"), toolsDockerfile, 0o644); err != nil {
		return "", "", err
	}
	tag := "omni-bench/tools:" + BubblewrapVersion + "-" + RipgrepVersion + "-" + arch
	engine := Docker{}
	if err := engine.Build(b.Ctx, build, tag, "linux/"+arch); err != nil {
		return "", "", fmt.Errorf("benchharness: building tools: %w", err)
	}
	id, err := dockerOutput(b.Ctx, "create", "--platform", "linux/"+arch, tag, "/bwrap")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = engine.Remove(context.Background(), id) }()
	for from, to := range map[string]string{"/bwrap": bwrap, "/rg": rg} {
		if _, err := dockerOutput(b.Ctx, "cp", id+":"+from, to); err != nil {
			return "", "", err
		}
		// bubblewrap refuses a copy anyone but root could swap.
		if err := os.Chmod(to, 0o755); err != nil {
			return "", "", err
		}
	}
	return bwrap, rg, nil
}

// Opencode downloads the pinned release and checks it against its hash.
func (b *Binaries) Opencode(arch string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.OpencodePath != "" {
		if !exists(b.OpencodePath) {
			return "", fmt.Errorf("benchharness: opencode binary %s doesn't exist", b.OpencodePath)
		}
		return b.OpencodePath, nil
	}
	rel, ok := opencodeReleases[arch]
	if !ok {
		return "", fmt.Errorf("benchharness: no opencode release for %s", arch)
	}
	dir, err := b.dir(arch)
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "opencode-"+OpencodeVersion)
	if exists(bin) {
		return bin, nil
	}
	req, err := http.NewRequestWithContext(b.Ctx, http.MethodGet,
		"https://github.com/anomalyco/opencode/releases/download/v"+OpencodeVersion+"/"+rel.asset, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("benchharness: opencode download: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != rel.sum {
		return "", fmt.Errorf("benchharness: opencode archive hash is %s, want %s", got, rel.sum)
	}
	tmp := filepath.Join(dir, "opencode-unpack")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	cmd := exec.CommandContext(b.Ctx, "tar", "-xzf", "-", "-C", tmp, "opencode")
	cmd.Stdin = bytes.NewReader(data)
	if msg, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("benchharness: unpacking opencode: %w: %s", err, msg)
	}
	return bin, os.Rename(filepath.Join(tmp, "opencode"), bin)
}

// GitCommit names this checkout, marking one with changes that aren't committed.
func GitCommit(ctx context.Context, repo string) (string, error) {
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = repo
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	head, err := run("rev-parse", "--short=12", "HEAD")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("benchharness: not a git checkout: %s", exit.Stderr)
		}
		return "", err
	}
	status, err := run("status", "--porcelain")
	if err != nil {
		return "", err
	}
	if status != "" {
		// The changes are hashed, so two different uncommitted builds don't share a
		// version and a campaign can't be resumed with another one.
		diff, err := run("diff", "HEAD", "--binary")
		if err != nil {
			return "", err
		}
		others, err := run("ls-files", "--others", "--exclude-standard", "-z")
		if err != nil {
			return "", err
		}
		sum := sha256.New()
		sum.Write([]byte(diff))
		for _, name := range strings.Split(others, "\x00") {
			if name == "" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(repo, name))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			fmt.Fprintf(sum, "\x00%s\x00%d\x00", name, len(data))
			sum.Write(data)
		}
		head += "-dirty-" + hex.EncodeToString(sum.Sum(nil))[:8]
	}
	return head, nil
}
