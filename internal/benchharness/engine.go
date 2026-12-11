package benchharness

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"
)

// NoNetwork is the network of a container that can reach nothing at all.
const NoNetwork = "none"

// Spec is a container to create. It has no field for a mount or an environment
// variable on purpose: nothing of this machine's goes into a container except
// what is copied in by name, so there is no way to hand one a credential.
type Spec struct {
	Name     string
	Image    string
	Network  string
	Platform string
	CPUs     float64
	MemoryMB int
	// SecurityOpts are what a harness's own sandbox needs from Docker.
	SecurityOpts []string
}

// ExecSpec is a command to run in a container.
type ExecSpec struct {
	Argv   []string
	Dir    string
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Detach leaves the command running in the background.
	Detach bool
	// User runs the command as this user of the container. Empty is the image's.
	User string
}

// Change is one path a container changed, from `docker diff`.
type Change struct {
	Kind string `json:"Kind"` // A, C or D
	Path string `json:"Path"`
}

// ImageInfo is what the runner needs to know about an image.
type ImageInfo struct {
	ID      string
	WorkDir string
	Arch    string
}

// Engine is what the runner asks of a container runtime.
type Engine interface {
	Create(ctx context.Context, s Spec) (id string, err error)
	Start(ctx context.Context, id string) error
	// Stop kills everything in the container, leaving its files.
	Stop(ctx context.Context, id string) error
	Remove(ctx context.Context, id string) error
	Exec(ctx context.Context, id string, e ExecSpec) (exit int, err error)
	// CopyIn copies a file on this machine to a path in the container.
	CopyIn(ctx context.Context, id, src, dst string) error
	// Archive streams a path in the container as a tar file.
	Archive(ctx context.Context, id, path string) (io.ReadCloser, error)
	Diff(ctx context.Context, id string) ([]Change, error)
	Commit(ctx context.Context, id string) (image string, err error)
	RemoveImage(ctx context.Context, image string) error
	Build(ctx context.Context, dir, tag, platform string) error
	Inspect(ctx context.Context, image string) (ImageInfo, error)
}

// Docker is an [Engine] over the docker command.
type Docker struct{}

var _ Engine = Docker{}

func dockerOutput(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, tail(errb.String(), 500))
	}
	return strings.TrimSpace(out.String()), nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// Create implements [Engine]. The container's main process only waits, so it
// lives until Stop and the work is done by Exec.
func (Docker) Create(ctx context.Context, s Spec) (string, error) {
	return dockerOutput(ctx, createArgs(s)...)
}

func createArgs(s Spec) []string {
	args := []string{"create", "--name", s.Name, "--network", s.Network, "--init",
		"--entrypoint", "/bin/sh"}
	if s.Platform != "" {
		args = append(args, "--platform", s.Platform)
	}
	if s.CPUs > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(s.CPUs, 'f', -1, 64))
	}
	if s.MemoryMB > 0 {
		args = append(args, "--memory", strconv.Itoa(s.MemoryMB)+"m")
	}
	for _, o := range s.SecurityOpts {
		args = append(args, "--security-opt", o)
	}
	return append(args, s.Image, "-c", "while :; do sleep 3600; done")
}

// Start implements [Engine].
func (Docker) Start(ctx context.Context, id string) error {
	_, err := dockerOutput(ctx, "start", id)
	return err
}

// Stop implements [Engine].
func (Docker) Stop(ctx context.Context, id string) error {
	_, err := dockerOutput(ctx, "kill", id)
	return err
}

// Remove implements [Engine].
func (Docker) Remove(ctx context.Context, id string) error {
	_, err := dockerOutput(ctx, "rm", "--force", "--volumes", id)
	return err
}

// Exec implements [Engine]. Cancelling ctx ends the local docker client, and
// what it was running goes on until the container is stopped.
func (Docker) Exec(ctx context.Context, id string, e ExecSpec) (int, error) {
	args := []string{"exec"}
	if e.Stdin != nil {
		args = append(args, "--interactive")
	}
	if e.Detach {
		args = append(args, "--detach")
	}
	if e.Dir != "" {
		args = append(args, "--workdir", e.Dir)
	}
	if e.User != "" {
		args = append(args, "--user", e.User)
	}
	for _, v := range e.Env {
		args = append(args, "--env", v)
	}
	args = append(append(args, id), e.Argv...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = e.Stdin, e.Stdout, e.Stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		return exit.ExitCode(), nil
	}
	return 0, err
}

// CopyIn implements [Engine].
//
// A file lands owned by root. `docker cp` keeps the owner of the file on this machine
// (the user's own uid on a Mac), and bubblewrap, which a native session starts its
// commands with, refuses a copy that anyone but root could replace.
func (Docker) CopyIn(ctx context.Context, id, src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		_, err := dockerOutput(ctx, "cp", "--archive=false", src, id+":"+dst)
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	var tarball bytes.Buffer
	tw := tar.NewWriter(&tarball)
	if err := tw.WriteHeader(&tar.Header{Name: path.Base(dst), Mode: int64(info.Mode().Perm()), Size: int64(len(data)),
		Uid: 0, Gid: 0, ModTime: info.ModTime(), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "docker", "cp", "-", id+":"+path.Dir(dst))
	var errb bytes.Buffer
	cmd.Stdin, cmd.Stderr = &tarball, &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker cp: %w: %s", err, tail(errb.String(), 500))
	}
	return nil
}

// dockerStream is docker's stdout, and waits for docker when it's closed.
type dockerStream struct {
	io.ReadCloser
	cmd  *exec.Cmd
	errb *bytes.Buffer
}

func (s *dockerStream) Close() error {
	_, _ = io.Copy(io.Discard, s.ReadCloser)
	err := s.ReadCloser.Close()
	if werr := s.cmd.Wait(); werr != nil {
		return fmt.Errorf("docker cp: %w: %s", werr, tail(s.errb.String(), 300))
	}
	return err
}

// Archive implements [Engine].
func (Docker) Archive(ctx context.Context, id, path string) (io.ReadCloser, error) {
	cmd := exec.CommandContext(ctx, "docker", "cp", id+":"+path, "-")
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &dockerStream{ReadCloser: out, cmd: cmd, errb: &errb}, nil
}

// Diff implements [Engine].
func (Docker) Diff(ctx context.Context, id string) ([]Change, error) {
	out, err := dockerOutput(ctx, "container", "diff", id)
	if err != nil {
		return nil, err
	}
	var changes []Change
	for _, line := range strings.Split(out, "\n") {
		if kind, path, ok := strings.Cut(line, " "); ok {
			changes = append(changes, Change{Kind: kind, Path: path})
		}
	}
	return changes, nil
}

// Commit implements [Engine].
func (Docker) Commit(ctx context.Context, id string) (string, error) {
	return dockerOutput(ctx, "commit", id)
}

// RemoveImage implements [Engine].
func (Docker) RemoveImage(ctx context.Context, image string) error {
	_, err := dockerOutput(ctx, "rmi", "--force", image)
	return err
}

// Build implements [Engine].
func (Docker) Build(ctx context.Context, dir, tag, platform string) error {
	// No provenance attestation: it carries the time, so every build of the same
	// files got a new ID. That broke a resume's pins, and a second runner's build
	// took the image out from under the first.
	_, err := dockerOutput(ctx, "build", "--quiet", "--provenance=false", "--platform", platform, "--tag", tag, dir)
	return err
}

// Inspect implements [Engine].
func (Docker) Inspect(ctx context.Context, image string) (ImageInfo, error) {
	out, err := dockerOutput(ctx, "image", "inspect", image)
	if err != nil {
		return ImageInfo{}, err
	}
	var got []struct {
		ID           string `json:"Id"`
		Architecture string
		Config       struct{ WorkingDir string }
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 1 {
		return ImageInfo{}, fmt.Errorf("docker image inspect %s: unreadable: %v", image, err)
	}
	return ImageInfo{ID: got[0].ID, WorkDir: got[0].Config.WorkingDir, Arch: got[0].Architecture}, nil
}
