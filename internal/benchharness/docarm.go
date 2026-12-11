package benchharness

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// DocArm is what a session has for Office files. The four arms of the document
// eval differ only here: the same omni, the same model backend, the same prompt.
type DocArm struct {
	Name string
	// Python says the Python document libraries are there for commands to use.
	Python bool
	// Doc says `omni doc` and the document engine are there.
	Doc bool
	// Guard says omni checks each Office file a turn changes and tells the model.
	Guard bool
}

// The arms, in the order a report lists them.
var (
	ArmShell  = DocArm{Name: "shell"}
	ArmPython = DocArm{Name: "python", Python: true}
	ArmDoc    = DocArm{Name: "doc", Python: true, Doc: true}
	ArmGuard  = DocArm{Name: "guard", Python: true, Doc: true, Guard: true}
	DocArms   = []DocArm{ArmShell, ArmPython, ArmDoc, ArmGuard}
)

// Mode is OMNI_BENCH_DOCUMENTS for a daemon in this arm.
func (a DocArm) mode() string {
	switch {
	case !a.Doc:
		return "off"
	case !a.Guard:
		return "no-guard"
	}
	return ""
}

// pyDir holds the image's Python document libraries. In an arm that has none, they
// wait on this machine while the session runs, as pyAside in the stage's scratch,
// and come back before the tests, which need them. Renaming them inside the
// container wasn't enough: a session that looked found them and used them.
const (
	pyDir   = "/opt/py"
	pyAside = "py.tar"
	// engineDir holds the engine's archive and the Node runtime's, by their release
	// names, which install-engine installs as a packaged omni's first start does.
	engineDir  = benchDir + "/bundles"
	onPathOmni = "/usr/local/bin/omni"
)

// DocNative is omni's native loop with a document arm. Persona names the scripted
// policy that stands in for a model, so a report can tell two runs of one arm apart.
type DocNative struct {
	Native
	Arm     DocArm
	Persona string
	// Engine is the document engine archive for the image's architecture. The Node
	// runtime it runs on is the node-runtime archive beside it, as make
	// document-engine leaves them. Empty means the one make document-engine left in
	// the repository's dist/ for the container's architecture.
	EngineArchive string
}

// Name implements [Harness].
func (d DocNative) Name() string { return "doc-" + d.Arm.Name + "-" + d.Persona }

// Payload implements [Harness].
func (d DocNative) Payload(arch string, b *Binaries) ([]Payload, error) {
	files, err := d.Native.Payload(arch, b)
	if err != nil {
		return nil, err
	}
	if d.Arm.Doc {
		if d.EngineArchive == "" && b != nil && b.Repo != "" {
			d.EngineArchive = filepath.Join(b.Repo, "dist", "document-engine", "document-engine-linux-"+arch+".tar.gz")
		}
		if d.EngineArchive == "" {
			return nil, fmt.Errorf("benchharness: arm %s needs the document engine archive", d.Arm.Name)
		}
		name := filepath.Base(d.EngineArchive)
		platform := strings.TrimSuffix(strings.TrimPrefix(name, "document-engine-"), ".tar.gz")
		runtime := "node-runtime-" + platform + ".tar.gz"
		files = append(files,
			Payload{d.EngineArchive, engineDir + "/" + name},
			Payload{filepath.Join(filepath.Dir(d.EngineArchive), runtime), engineDir + "/" + runtime})
		// A person's omni is on their PATH, and `omni doc` is the command a session runs.
		omni, err := b.Omni(arch)
		if err != nil {
			return nil, err
		}
		files = append(files, Payload{omni, onPathOmni})
	}
	return files, nil
}

// Start implements [Harness].
func (d DocNative) Start(ctx context.Context, s *Stage) error {
	conf := filepath.Join(s.Scratch, "omni.conf")
	if err := os.WriteFile(conf, []byte(fmt.Sprintf(nativeConfig, s.ModelURL, s.Model)), 0o644); err != nil {
		return err
	}
	if err := mustExec(ctx, s, "mkdir", "-p", omniHome); err != nil {
		return err
	}
	if err := s.Engine.CopyIn(ctx, s.Container, conf, omniHome+"/omni.conf"); err != nil {
		return err
	}
	if !d.Arm.Python {
		if err := setAside(ctx, s); err != nil {
			return err
		}
	}
	env := []string{"OMNI_HOME=" + omniHome, "OMNI_BENCH_DOCUMENTS=" + d.Arm.mode()}
	if d.Arm.Doc {
		var out strings.Builder
		exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{
			Argv: []string{benchBin, "install-engine", "--dir", engineDir},
			Env:  env, Stdout: &out, Stderr: &out})
		if err != nil || exit != 0 {
			return fmt.Errorf("benchharness: installing the document engine: exit %d: %s %v", exit, tail(out.String(), 300), err)
		}
	}
	_, err := s.Engine.Exec(ctx, s.Container, ExecSpec{Argv: []string{omniBin, "serve"}, Env: env, Detach: true})
	return err
}

// Run implements [Harness]: the task's prompt, its own follow-up if it has one,
// then the same follow-up in every arm.
func (d DocNative) Run(ctx context.Context, s *Stage) (AgentEnd, error) {
	argv := []string{benchBin, "drive", "--model", s.Model}
	if s.Task.FollowUp != "" {
		argv = append(argv, "--follow-up", s.Task.FollowUp)
	}
	argv = append(argv, "--follow-up", FollowUp)
	var out strings.Builder
	exit, err := s.Engine.Exec(ctx, s.Container, ExecSpec{
		Argv:   argv,
		Dir:    s.WorkDir,
		Env:    []string{"OMNI_HOME=" + omniHome, "OMNI_BENCH_DOCUMENTS=" + d.Arm.mode()},
		Stdin:  strings.NewReader(s.Task.Instruction),
		Stdout: &out,
		Stderr: s.Log,
	})
	end := AgentEnd{Exit: exit}
	if err != nil {
		return end, err
	}
	end.Code = strings.TrimSpace(tail(out.String(), 200))
	return end, nil
}

// PrepareVerify implements [VerifyPreparer]: the libraries come back, and the
// untouched input goes where the preservation check reads it.
func (d DocNative) PrepareVerify(ctx context.Context, s *Stage) error {
	if !d.Arm.Python {
		if err := bringBack(ctx, s); err != nil {
			return err
		}
	}
	return putOriginals(ctx, s)
}

// setAside copies the Python libraries out of the container and removes them there.
func setAside(ctx context.Context, s *Stage) error {
	rc, err := s.Engine.Archive(ctx, s.Container, pyDir)
	if err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(s.Scratch, pyAside))
	if err != nil {
		rc.Close()
		return err
	}
	_, err = io.Copy(f, rc)
	if cerr := rc.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("benchharness: setting the Python libraries aside: %w", err)
	}
	return mustExec(ctx, s, "rm", "-rf", pyDir)
}

// bringBack restores what setAside took, as it was, for the tests.
func bringBack(ctx context.Context, s *Stage) error {
	const in = "/tmp/" + pyAside
	if err := s.Engine.CopyIn(ctx, s.Container, filepath.Join(s.Scratch, pyAside), in); err != nil {
		return err
	}
	if err := mustExec(ctx, s, "tar", "-xf", in, "-C", path.Dir(pyDir)); err != nil {
		return err
	}
	if err := mustExec(ctx, s, "rm", "-f", in); err != nil {
		return err
	}
	return os.Remove(filepath.Join(s.Scratch, pyAside)) // hundreds of MB, no use once back
}

// Residue implements [Harness].
func (d DocNative) Residue() []string { return append(d.Native.Residue(), onPathOmni) }

// Traces implements [Harness]: the session's log, not the engine installed beside it.
func (DocNative) Traces() []string { return []string{omniHome + "/sessions"} }

// DocControl is the do-nothing control with the document eval's verifier set up.
type DocControl struct{ Null }

// Name implements [Harness].
func (DocControl) Name() string { return "control-null" }

// PrepareVerify implements [VerifyPreparer].
func (DocControl) PrepareVerify(ctx context.Context, s *Stage) error { return putOriginals(ctx, s) }

func putOriginals(ctx context.Context, s *Stage) error {
	if err := mustExec(ctx, s, "mkdir", "-p", "/logs/original"); err != nil {
		return err
	}
	return s.Engine.CopyIn(ctx, s.Container, filepath.Join(s.Task.Dir, "environment")+"/.", "/logs/original")
}
