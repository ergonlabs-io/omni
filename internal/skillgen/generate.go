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
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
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
	// Replace says the person agreed to replace a pending version already there,
	// which becomes superseded.
	Replace bool
	Now     func() time.Time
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

// ErrPending is a skill that has a pending version already: replacing it is the
// person's to agree to.
var ErrPending = errors.New("this skill has a pending version already: replace it only if you mean to")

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

// Generate makes a skill's pending version from a recording: one call to the model,
// then Go's derivations and checks, then the files. A refused plan writes nothing.
// Whatever happens, once it returns the recording holds no keyframe.
func Generate(ctx context.Context, o Options) (res *Result, err error) {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	// Generation-only evidence ends with the call, sent or not.
	defer func() {
		if derr := o.Store.DropFrames(o.Project, o.Recording); derr != nil && err == nil {
			res, err = nil, fmt.Errorf("deleting the recording's pictures: %w", derr)
		}
	}()
	t, err := o.Store.Trace(o.Project, o.Recording)
	if err != nil {
		return nil, err
	}
	if err := Ready(t); err != nil {
		return nil, err
	}
	dir, err := SkillDir(o.Home, o.Project, t.Skill)
	if err != nil {
		return nil, err
	}
	pending := filepath.Join(dir, "pending")
	if _, err := os.Stat(pending); err == nil && !o.Replace {
		return nil, ErrPending
	}
	var images [][]byte
	var seqs []int
	if o.Model.TakesImages() {
		err := o.Store.SendFrames(o.Project, o.Recording, func(seq int, png []byte) error {
			images = append(images, png)
			seqs = append(seqs, seq)
			return nil
		})
		if err != nil && !errors.Is(err, skillrec.ErrNotConfirmed) {
			return nil, err
		}
		if errors.Is(err, skillrec.ErrNotConfirmed) {
			images, seqs = nil, nil
		}
	}
	user, err := UserPrompt(t, seqs)
	if err != nil {
		return nil, err
	}
	answer, err := o.Model.Generate(ctx, Request{System: system, User: user, Images: images})
	sent := len(images)
	images = nil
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
	res.Dir = pending
	if err := writePending(dir, map[string][]byte{"plan.json": append(planJSON, '\n'), "meta.json": append(metaJSON, '\n'),
		"SKILL.md": []byte(res.SkillMD), "questions.json": append(qJSON, '\n')}, now()); err != nil {
		return nil, err
	}
	return res, nil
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
func writePending(dir string, files map[string][]byte, now time.Time) error {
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
		old := filepath.Join(dir, "superseded", now.UTC().Format("20060102T150405.000000000Z"))
		if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
			return err
		}
		if err := os.Rename(pending, old); err != nil {
			return err
		}
	}
	return os.Rename(tmp, pending)
}
