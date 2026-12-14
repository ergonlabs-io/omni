package skillgen

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Options are one generation.
type Options struct {
	// Home is omni's home: a skill's pending version goes to
	// projects/<project>/skills/<name>/pending/ under it.
	Home      string
	Store     *skillrec.Store
	Project   event.ProjectID
	Recording string
	Model     Model
	// Review is the person's confirmations for this generation, as they gave them:
	// the generation works from these, not from whatever the recording's journal
	// holds by the time it reads it.
	Review skillrec.Review
	// Frames are the hashes of the masked pictures the person looked at and agreed to
	// send with this generation, exactly as listed. None is sent otherwise.
	Frames []string
	// ImageLongEdge is what a picture is scaled down to before it is sent. Zero is
	// the default.
	ImageLongEdge int
	// Replace says the person agreed to replace a pending version already there,
	// which becomes superseded.
	Replace     bool
	ReplaceHash string
	// Admit is asked, with the model's name, just before the call: an error refuses
	// it, as an exhausted budget does. Charge is told what the call used, when the
	// provider said.
	Admit  func(model string) error
	Charge func(event.ModelUsage)
	Now    func() time.Time
}

// Result is a pending version written.
type Result struct {
	Dir        string
	Plan       *skillrun.Plan
	PlanHash   string
	SkillMD    string
	Questions  []Question
	FramesSent int
}

// Meta is a pending version's meta.json: where it came from. plan_hash covers
// plan.json only, so this doesn't change it.
type Meta struct {
	State     string    `json:"state"` // pending
	CreatedAt time.Time `json:"created_at"`
	PlanHash  string    `json:"plan_hash"`
	Source    struct {
		Recordings  []string `json:"recordings"`
		TraceSchema int      `json:"trace_schema"`
		Generator   struct {
			Model   string   `json:"model"`
			Tainted []string `json:"tainted"`
		} `json:"generator"`
	} `json:"source"`
}

// The bounds on what one call may carry, checked before it is made.
const (
	MaxEvents      = 2 * MaxSteps
	MaxPromptBytes = 256 << 10
	MaxFrames      = 8
	MaxFrameBytes  = 4 << 20 // all of them together
)

var (
	// ErrPending is a skill that has a pending version already: replacing it is the
	// person's to agree to.
	ErrPending = errors.New("this skill has a pending version already: replace it only if you mean to")
	// ErrBusy is a project that is generating a skill already.
	ErrBusy = errors.New("a skill is being generated in this project already: wait for it to finish")
	// ErrFramesChanged is a set of pictures that isn't the one the person agreed to.
	ErrFramesChanged = errors.New("the pictures changed since you looked at them: look again before any is sent")
)

var skillName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// SkillDir is where a project's skill lives.
func SkillDir(home string, project event.ProjectID, skill string) (string, error) {
	name := string(project)
	if name == "" || name == "." || name == ".." || len(name) > 128 || filepath.Base(name) != name {
		return "", fmt.Errorf("skillgen: %q isn't a project", name)
	}
	if !skillName.MatchString(skill) {
		return "", fmt.Errorf("skillgen: %q isn't a skill's name", skill)
	}
	return filepath.Join(home, "projects", name, "skills", skill), nil
}

// PublishLockName is the lock the skill store and the generator share for changing a
// project's published skill files. It is held briefly, never across a model call.
const PublishLockName = ".publish.lock"

// PublishWait bounds how long a publication waits for another to finish.
const PublishWait = 15 * time.Second

// lock is a project's generation lock, across processes: one generation at a time
// per project, from the pending check to the write. It is not the publication lock,
// so the store can be read and changed while a model call is out.
func lock(home string, project event.ProjectID) (func(), error) {
	dir := filepath.Join(home, "projects", string(project), "skills")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, ".generate.lock")
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(fd)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() { syscall.Close(fd) }, nil
}

// frames are the pictures the person agreed to send: exactly the set there is now, by
// hash, read once and checked again as read.
func frames(o Options) ([][]byte, []int, error) {
	if len(o.Frames) == 0 {
		return nil, nil, nil
	}
	now, err := o.Store.Frames(o.Project, o.Recording)
	if err != nil {
		return nil, nil, err
	}
	if len(now) != len(o.Frames) || len(now) > MaxFrames {
		if len(now) > MaxFrames {
			return nil, nil, fmt.Errorf("%w: more than %d pictures can't go with one request", ErrRefused, MaxFrames)
		}
		return nil, nil, ErrFramesChanged
	}
	var images [][]byte
	var seqs []int
	total := 0
	for i, f := range now {
		data, err := os.ReadFile(f.Path)
		if err != nil {
			return nil, nil, err
		}
		sum := sha256.Sum256(data)
		if f.SHA256 != o.Frames[i] || hex.EncodeToString(sum[:]) != o.Frames[i] {
			return nil, nil, ErrFramesChanged
		}
		// What was looked at is scaled like any picture a model is shown.
		if data, _, err = tools.FitImage(data, o.ImageLongEdge, ""); err != nil {
			return nil, nil, fmt.Errorf("%w: a picture can't be sent: %v", ErrRefused, err)
		}
		if total += len(data); total > MaxFrameBytes {
			return nil, nil, fmt.Errorf("%w: the pictures are over %d bytes together", ErrRefused, MaxFrameBytes)
		}
		images, seqs = append(images, data), append(seqs, f.Seq)
	}
	return images, seqs, nil
}

// Generate makes a skill's pending version from a recording: one call to the model,
// then Go's derivations and checks, then the files. A refused plan writes nothing.
// Once the model has been called, the recording holds no keyframe, sent or not;
// refused before any call, the pictures stay for the person to try again.
func Generate(ctx context.Context, o Options) (res *Result, err error) {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	unlock, err := lock(o.Home, o.Project)
	if err != nil {
		return nil, err
	}
	defer unlock()
	t, err := o.Store.Trace(o.Project, o.Recording)
	if err != nil {
		return nil, err
	}
	t = t.WithReview(o.Review)
	if err := Ready(t); err != nil {
		return nil, err
	}
	if len(t.Events) > MaxEvents {
		return nil, fmt.Errorf("%w: the recording has %d steps and marks, more than one skill's %d", ErrRefused, len(t.Events), MaxEvents)
	}
	dir, err := SkillDir(o.Home, o.Project, t.Skill)
	if err != nil {
		return nil, err
	}
	// Checked before the call and again, under the same locks, at the write: the
	// locks are not held while the model is out.
	if err = checkPending(o, dir, t.Skill, nil); err != nil {
		return nil, err
	}
	var images [][]byte
	var seqs []int
	if o.Model.TakesImages() {
		if images, seqs, err = frames(o); err != nil {
			return nil, err
		}
	}
	user, err := UserPrompt(t, seqs)
	if err != nil {
		return nil, err
	}
	if len(user)+len(system) > MaxPromptBytes {
		return nil, fmt.Errorf("%w: the recording is too big for one request", ErrRefused)
	}
	if o.Admit != nil {
		if err := o.Admit(o.Model.Name()); err != nil {
			return nil, err
		}
	}
	// From here the model is called: generation-only evidence ends with the call,
	// sent or not.
	defer func() {
		if derr := o.Store.DropFrames(o.Project, o.Recording); derr != nil {
			res, err = nil, errors.Join(err, fmt.Errorf("deleting the recording's pictures: %w", derr))
		}
	}()
	attemptDir := filepath.Join(filepath.Dir(dir), ".attempts", t.Skill)
	if err = os.MkdirAll(attemptDir, 0700); err != nil {
		return nil, err
	}
	attempt := now().UTC()
	if err = generationJournal(attemptDir, "generation", "running", "", attempt); err != nil {
		return nil, err
	}
	defer func() {
		state := "valid_ir"
		if err != nil {
			state = "failed"
		}
		if e := generationJournal(attemptDir, "generation", state, "", now()); e != nil {
			res = nil
			err = errors.Join(err, e)
		}
	}()
	answer, usage, err := o.Model.Generate(ctx, Request{System: system, User: user, Images: images})
	sent := len(images)
	images = nil
	if usage != nil && o.Charge != nil {
		o.Charge(*usage)
	}
	if err != nil {
		return nil, fmt.Errorf("the skill generator's model: %w", err)
	}
	p, err := Parse(answer)
	if err != nil {
		return nil, err
	}
	read := func(ref string, v any) error { return o.Store.Capture(o.Project, o.Recording, ref, v) }
	plan, err := Build(t, read, p)
	if err != nil {
		return nil, err
	}
	res = &Result{Plan: plan, SkillMD: SkillMD(plan, t), Questions: Questions(plan, t), FramesSent: sent}
	planJSON, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return nil, err
	}
	res.PlanHash = PlanHash(plan)
	var meta Meta
	meta.State, meta.CreatedAt, meta.PlanHash = "pending", now().UTC(), res.PlanHash
	meta.Source.Recordings, meta.Source.TraceSchema = []string{t.ID}, t.TraceSchema
	meta.Source.Generator.Model = o.Model.Name()
	meta.Source.Generator.Tainted = []string{"page"}
	if sent > 0 {
		meta.Source.Generator.Tainted = append(meta.Source.Generator.Tainted, "image")
	}
	metaJSON, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return nil, err
	}
	qJSON, err := json.MarshalIndent(res.Questions, "", "  ")
	if err != nil {
		return nil, err
	}
	res.Dir = filepath.Join(dir, "pending")
	write := func() error {
		return writePending(dir, map[string][]byte{"plan.json": append(planJSON, '\n'), "meta.json": append(metaJSON, '\n'),
			"SKILL.md": []byte(res.SkillMD), "questions.json": append(qJSON, '\n')}, o.Replace, now())
	}
	if err := checkPending(o, dir, t.Skill, write); err != nil {
		return nil, err
	}
	return res, nil
}

// checkPending takes the publication lock and the skill's run lock, checks the
// pending version is still the one the person agreed to replace (or that there is
// none), and then runs then, if given, under both. A running trial keeps the run
// lock, so a replacement never detaches it from the version it is testing.
func checkPending(o Options, dir, skill string, then func() error) error {
	release, err := publishLocks(o.Home, o.Project, skill)
	if err != nil {
		return err
	}
	defer release()
	if _, err := os.Stat(filepath.Join(dir, "pending")); err == nil {
		if !o.Replace {
			return ErrPending
		}
		var old Meta
		data, err := os.ReadFile(filepath.Join(dir, "pending", "meta.json"))
		if err != nil {
			return err
		}
		if err = json.Unmarshal(data, &old); err != nil {
			return err
		}
		if o.ReplaceHash == "" || old.PlanHash != o.ReplaceHash {
			return errors.New("the pending plan changed since it was shown: review replacement again")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if then == nil {
		return nil
	}
	return then()
}

// publishLocks is the project's publication lock, waited for up to PublishWait, and
// then the skill's run lock, which a running trial or run holds.
func publishLocks(home string, project event.ProjectID, skill string) (func(), error) {
	dir := filepath.Join(home, "projects", string(project), "skills")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	open := func(name string) (int, error) {
		path := filepath.Join(dir, name)
		fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return -1, &os.PathError{Op: "open", Path: path, Err: err}
		}
		return fd, nil
	}
	pub, err := open(PublishLockName)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(PublishWait)
	for {
		err = syscall.Flock(pub, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || !time.Now().Before(deadline) {
			syscall.Close(pub)
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, ErrBusy
			}
			return nil, err
		}
		time.Sleep(25 * time.Millisecond)
	}
	run, err := open(".run-" + skill + ".lock")
	if err != nil {
		syscall.Close(pub)
		return nil, err
	}
	if err = syscall.Flock(run, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(run)
		syscall.Close(pub)
		return nil, ErrBusy
	}
	return func() { syscall.Close(run); syscall.Close(pub) }, nil
}

// PlanHash is the hash of a plan's canonical JSON: what a trial and an accept are
// bound to.
func PlanHash(p *skillrun.Plan) string {
	data, _ := json.Marshal(p)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// writePending writes a pending version whole: into a folder of its own, then renamed
// into place, so a reader finds all of it or none. One there before becomes
// superseded.
func writePending(dir string, files map[string][]byte, replace bool, now time.Time) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".pending-"+hex.EncodeToString(b[:]))
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for name, data := range files {
		f, err := os.OpenFile(filepath.Join(tmp, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	pending := filepath.Join(dir, "pending")
	if _, err := os.Stat(pending); err == nil {
		if !replace {
			return ErrPending
		}
		old := filepath.Join(dir, "superseded", now.UTC().Format("20060102T150405.000000000Z"))
		if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
			return err
		}
		var meta Meta
		data, err := os.ReadFile(filepath.Join(pending, "meta.json"))
		if err != nil {
			return err
		}
		if err = json.Unmarshal(data, &meta); err != nil {
			return err
		}
		meta.State = "superseded"
		data, err = json.MarshalIndent(meta, "", "  ")
		if err != nil {
			return err
		}
		// Replace the metadata whole before moving the old proposal.
		f, err := os.CreateTemp(pending, ".meta-*")
		if err != nil {
			return err
		}
		tmpMeta := f.Name()
		defer os.Remove(tmpMeta)
		if err = f.Chmod(0600); err == nil {
			_, err = f.Write(append(data, '\n'))
		}
		if err == nil {
			err = f.Sync()
		}
		cerr := f.Close()
		if err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		if err = os.Rename(tmpMeta, filepath.Join(pending, "meta.json")); err != nil {
			return err
		}
		// A superseded version keeps no trial evidence: it would outlive the
		// retention that applies to it.
		if err = os.RemoveAll(filepath.Join(pending, "captures")); err != nil {
			return err
		}
		if err = generationJournal(dir, "version", "superseded", meta.PlanHash, now); err != nil {
			return err
		}
		if err := os.Rename(pending, old); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, pending); err != nil {
		return err
	}
	var meta Meta
	if err := json.Unmarshal(files["meta.json"], &meta); err != nil {
		return err
	}
	return generationJournal(dir, "version", "pending", meta.PlanHash, now)
}

func generationJournal(dir, machine, state, hash string, now time.Time) error {
	f, err := os.OpenFile(filepath.Join(dir, "journal.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	data, _ := json.Marshal(map[string]any{"at": now.UTC(), "machine": machine, "state": state, "plan_hash": hash, "by": "person"})
	if _, err = f.Write(append(data, '\n')); err != nil {
		return err
	}
	return f.Sync()
}
