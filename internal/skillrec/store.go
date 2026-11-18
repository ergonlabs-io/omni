package skillrec

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A home's recordings are at projects/<project>/recordings/<recording>/ under omni's
// home, which is on the sandbox floor: no session's command reaches them. Folders are
// 0700 and files 0600. A recording holds:
//
//	meta.json      its state and clock
//	journal.jsonl  whole steps and marks, as the trace keeps them, one a line, each
//	               synced before the next: a restart leaves it up to its last whole step
//	trace.json     the trace compiled from the journal, at stop or recovery
//	captures/      literals: typed values, row cells, identifiers, keyframes, the
//	               page excerpts, and the recording's HMAC key, which dies with them
//
// Nothing in meta, journal or trace is a literal: only references into captures.

// TraceRetention is how long a sanitised trace is kept when no version cites it.
const TraceRetention = 30 * 24 * time.Hour

var (
	// ErrNotFound is a recording that isn't there.
	ErrNotFound = errors.New("no such recording")
	skillName   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	recID       = regexp.MustCompile(`^rec_[0-9a-f]{16}$`)
)

// Store is a home's recordings.
type Store struct {
	home string
	now  func() time.Time
}

// NewStore is the recordings under omniHome.
func NewStore(omniHome string) *Store { return &Store{home: omniHome, now: time.Now} }

// Meta is a recording's state, without its steps.
type Meta struct {
	TraceSchema int             `json:"trace_schema"`
	ID          string          `json:"id"`
	Project     event.ProjectID `json:"project"`
	Skill       string          `json:"skill"`
	Origin      string          `json:"origin"`
	// Site is the shipped practice site Origin was, by name, when it was one.
	Site      string    `json:"site,omitempty"`
	How       string    `json:"how"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	// CapturesGone is when the captures were deleted, by retention or a restart.
	CapturesGone time.Time `json:"captures_gone,omitzero"`
}

func checkProject(id event.ProjectID) error {
	name := string(id)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || len(name) > 128 {
		return fmt.Errorf("skillrec: %q isn't a project", name)
	}
	return nil
}

// Dir is where a project's recordings are.
func (s *Store) Dir(project event.ProjectID) (string, error) {
	if err := checkProject(project); err != nil {
		return "", err
	}
	return filepath.Join(s.home, "projects", string(project), "recordings"), nil
}

func (s *Store) path(project event.ProjectID, id string) (string, error) {
	if !recID.MatchString(id) {
		return "", fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	dir, err := s.Dir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, id), nil
}

// writeFile writes a file whole, through a rename, synced.
func writeFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(data, '\n'))
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// Recording is one recording open for writing.
type Recording struct {
	s    *Store
	dir  string
	mu   sync.Mutex
	meta Meta
	j    *os.File
	key  []byte
	n    int               // captures written
	refs map[int][]string  // captures by the step they belong to
	ids  map[string]string // identifier -> its capture, so one id is one variable
}

// create makes a new recording, with its key.
func (s *Store) create(project event.ProjectID, skill, origin, site, how string) (*Recording, error) {
	if !skillName.MatchString(skill) {
		return nil, errors.New("a skill's name is lower-case letters, digits and dashes, starting with a letter")
	}
	dir, err := s.Dir(project)
	if err != nil {
		return nil, err
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	id := "rec_" + hex.EncodeToString(b[:])
	path := filepath.Join(dir, id)
	if err := os.MkdirAll(filepath.Join(path, "captures", "frames"), 0o700); err != nil {
		return nil, err
	}
	for _, d := range []string{filepath.Join(s.home, "projects", string(project)), dir, path, filepath.Join(path, "captures")} {
		_ = os.Chmod(d, 0o700)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := writeFile(filepath.Join(path, "captures", "key"), []byte(hex.EncodeToString(key))); err != nil {
		return nil, err
	}
	r := &Recording{s: s, dir: path, key: key, refs: map[int][]string{}, ids: map[string]string{},
		meta: Meta{TraceSchema: TraceSchema, ID: id, Project: project, Skill: skill, Origin: origin, Site: site, How: how, State: StateRecording, StartedAt: s.now().UTC()}}
	if err := writeJSON(filepath.Join(path, "meta.json"), r.meta); err != nil {
		return nil, err
	}
	j, err := os.OpenFile(filepath.Join(path, "journal.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	r.j = j
	return r, nil
}

// ID is the recording's.
func (r *Recording) ID() string { return r.meta.ID }

// Dir is the recording's folder.
func (r *Recording) Dir() string { return r.dir }

// entry is one line of the journal.
type entry struct {
	Op        string     `json:"op"`
	Event     *Event     `json:"event,omitempty"`
	Seqs      []int      `json:"seqs,omitempty"`
	Seq       int        `json:"seq,omitempty"`
	Ref       string     `json:"ref,omitempty"`
	Mark      *Mark      `json:"mark,omitempty"`
	Note      *Note      `json:"note,omitempty"`
	Gap       *Gap       `json:"gap,omitempty"`
	Goal      string     `json:"goal,omitempty"`
	Proposals []Proposal `json:"proposals,omitempty"`
	Identity  *Identity  `json:"identity,omitempty"`
	Review    *Review    `json:"review,omitempty"`
}

// append writes one entry and syncs it, so what is in the journal is whole.
func (r *Recording) append(e entry) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if r.j == nil {
		return errors.New("this recording is closed")
	}
	if _, err := r.j.Write(append(data, '\n')); err != nil {
		return err
	}
	return r.j.Sync()
}

// capture keeps a literal for a step, and says how the trace refers to it.
func (r *Recording) capture(seq int, kind string, v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	r.n++
	ref := fmt.Sprintf("%s:%d", kind, r.n)
	if err := writeFile(filepath.Join(r.dir, "captures", fmt.Sprintf("%s-%d.json", kind, r.n)), data); err != nil {
		return "", err
	}
	r.refs[seq] = append(r.refs[seq], ref)
	return ref, nil
}

// pageText is a page's text as the trace keeps it: inline when it holds no digit;
// otherwise each run of digits shows as {n} and the whole text is a capture. A text
// the scans refuse is Withheld, and kept nowhere.
func (r *Recording) pageText(seq int, kind, s string) (string, string, error) {
	c := clean(s)
	if c == "" || c == Withheld || !strings.ContainsFunc(c, unicode.IsDigit) {
		return c, "", nil
	}
	ref, err := r.capture(seq, kind, c)
	if err != nil {
		return "", "", err
	}
	return maskDigits(c), ref, nil
}

// unwrite takes steps out of the journal itself, written again whole through a
// rename, and notes the take-back so marks and notes on them go too.
func (r *Recording) unwrite(seqs []int) error {
	path := filepath.Join(r.dir, "journal.jsonl")
	entries, err := readJournal(path)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, e := range entries {
		if e.Op == "event" && e.Event != nil && slices.Contains(seqs, e.Event.Seq) {
			continue
		}
		if e.Op == "proposals" {
			e.Proposals = slices.DeleteFunc(e.Proposals, func(p Proposal) bool { return slices.Contains(seqs, p.Seq) })
			if len(e.Proposals) == 0 {
				continue
			}
		}
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		buf.Write(append(data, '\n'))
	}
	data, _ := json.Marshal(entry{Op: "drop", Seqs: seqs})
	buf.Write(append(data, '\n'))
	if r.j != nil {
		r.j.Close()
		r.j = nil
	}
	if err := writeFile(path, buf.Bytes()); err != nil {
		return err
	}
	j, err := openJournal(r.dir)
	if err != nil {
		return err
	}
	r.j = j
	return nil
}

// idCapture is an identifier's capture: the same identifier is the same reference.
func (r *Recording) idCapture(seq int, id string) (string, error) {
	if ref, ok := r.ids[id]; ok {
		return ref, nil
	}
	ref, err := r.capture(seq, "id", id)
	if err == nil {
		r.ids[id] = ref
	}
	return ref, err
}

// forget deletes a step's captures and keyframe: a sign-in found later takes them back.
func (r *Recording) forget(seq int, framesOnly bool) {
	_ = os.Remove(filepath.Join(r.dir, "captures", "frames", fmt.Sprintf("%d.png", seq)))
	if framesOnly {
		return
	}
	for _, ref := range r.refs[seq] {
		if kind, n, ok := strings.Cut(ref, ":"); ok {
			if kind == "id" {
				for id, x := range r.ids {
					if x == ref {
						delete(r.ids, id)
					}
				}
			}
			_ = os.Remove(filepath.Join(r.dir, "captures", kind+"-"+n+".json"))
		}
	}
	delete(r.refs, seq)
}

// finish compiles the trace and sets the recording's state.
func (r *Recording) finish(state string) (*Trace, error) {
	if r.j != nil {
		r.j.Close()
		r.j = nil
	}
	r.meta.State = state
	r.meta.EndedAt = r.s.now().UTC()
	if err := writeJSON(filepath.Join(r.dir, "meta.json"), r.meta); err != nil {
		return nil, err
	}
	return r.s.compile(r.dir, r.meta)
}

// readJournal is a journal's whole entries. A line that doesn't parse, which is the
// last one when the daemon stopped mid-write, ends it.
func readJournal(path string) ([]entry, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e entry
		if json.Unmarshal(line, &e) != nil {
			break
		}
		out = append(out, e)
	}
	return out, nil
}

// compile replays a journal into a trace, adds what code derives, and writes it.
func (s *Store) compile(dir string, meta Meta) (*Trace, error) {
	entries, err := readJournal(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		return nil, err
	}
	t := &Trace{TraceSchema: TraceSchema, ID: meta.ID, Skill: meta.Skill, Origin: meta.Origin, Site: meta.Site, State: meta.State, StartedAt: meta.StartedAt, Start: Start{How: meta.How}}
	gone := map[int]bool{}
	for _, e := range entries {
		switch e.Op {
		case "event":
			if e.Event != nil {
				t.Events = append(t.Events, *e.Event)
			}
			t.Proposals = append(t.Proposals, e.Proposals...)
		case "drop":
			for _, seq := range e.Seqs {
				gone[seq] = true
			}
			t.Events = slices.DeleteFunc(t.Events, func(x Event) bool { return gone[x.Seq] })
		case "frame":
			for i := range t.Events {
				if t.Events[i].Seq == e.Seq {
					t.Events[i].FrameRef = e.Ref
				}
			}
		case "unframe":
			for i := range t.Events {
				if slices.Contains(e.Seqs, t.Events[i].Seq) {
					t.Events[i].FrameRef = ""
				}
			}
		case "mark":
			if e.Mark != nil {
				t.Marks = append(t.Marks, *e.Mark)
			}
		case "note":
			if e.Note != nil {
				t.Notes = append(t.Notes, *e.Note)
			}
		case "gap":
			if e.Gap != nil {
				t.Gaps = append(t.Gaps, *e.Gap)
			}
		case "goal":
			t.Goal = e.Goal
		case "proposals":
			t.Proposals = append(t.Proposals, e.Proposals...)
		case "identity":
			t.Identity = e.Identity
		case "attended_only":
			t.AttendedOnly = true
		case "review":
			t.Review = e.Review
		}
	}
	keep := func(seq int) bool { return !gone[seq] }
	t.Marks = slices.DeleteFunc(t.Marks, func(m Mark) bool { return !keep(m.Seq) })
	t.Notes = slices.DeleteFunc(t.Notes, func(n Note) bool { return !keep(n.Seq) })
	t.Proposals = slices.DeleteFunc(t.Proposals, func(p Proposal) bool { return !keep(p.Seq) })
	if !meta.CapturesGone.IsZero() {
		// The captures are gone, and every reference with them, and the HMACs, whose
		// key went too.
		t.CapturesGone = true
		for i := range t.Events {
			unref(&t.Events[i])
		}
		if t.Identity != nil {
			t.Identity.IDRef = ""
		}
		t.Proposals = slices.DeleteFunc(t.Proposals, func(p Proposal) bool { return p.Kind == "link" })
	}
	derive(t)
	applyReview(t)
	if err := writeJSON(filepath.Join(dir, "trace.json"), t); err != nil {
		return nil, err
	}
	return t, nil
}

// Trace reads a recording's trace, compiling it if it hasn't been.
func (s *Store) Trace(project event.ProjectID, id string) (*Trace, error) {
	dir, err := s.path(project, id)
	if err != nil {
		return nil, err
	}
	var meta Meta
	if err := readJSON(filepath.Join(dir, "meta.json"), &meta); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return nil, err
	}
	if meta.TraceSchema > TraceSchema {
		return nil, fmt.Errorf("recording %s was made by a newer omni (trace_schema %d)", id, meta.TraceSchema)
	}
	var t Trace
	if err := readJSON(filepath.Join(dir, "trace.json"), &t); err == nil && t.State == meta.State {
		return &t, nil
	}
	return s.compile(dir, meta)
}

// List is a project's recordings, oldest first.
func (s *Store) List(project event.ProjectID) ([]Meta, error) {
	dir, err := s.Dir(project)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Meta
	for _, e := range ents {
		if !e.IsDir() || !recID.MatchString(e.Name()) {
			continue
		}
		var m Meta
		if readJSON(filepath.Join(dir, e.Name(), "meta.json"), &m) == nil {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b Meta) int { return a.StartedAt.Compare(b.StartedAt) })
	return out, nil
}

// Capture reads one capture of a recording, while the captures live.
func (s *Store) Capture(project event.ProjectID, id, ref string, v any) error {
	dir, err := s.path(project, id)
	if err != nil {
		return err
	}
	kind, n, ok := strings.Cut(ref, ":")
	if !ok || !regexp.MustCompile(`^[a-z]+$`).MatchString(kind) || !regexp.MustCompile(`^[0-9]+$`).MatchString(n) {
		return fmt.Errorf("%q isn't a capture", ref)
	}
	if err := readJSON(filepath.Join(dir, "captures", kind+"-"+n+".json"), v); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("that capture is gone: captures are deleted after sessions.capture_retention_days, or at a restart when that is 0")
		}
		return err
	}
	return nil
}

// projects is every project with recordings.
func (s *Store) projects() ([]event.ProjectID, error) {
	ents, err := os.ReadDir(filepath.Join(s.home, "projects"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []event.ProjectID
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.home, "projects", e.Name(), "recordings")); err == nil {
			out = append(out, event.ProjectID(e.Name()))
		}
	}
	return out, nil
}

// Recover is the daemon starting: a recording it was in the middle of is interrupted,
// kept up to its last whole step. With captureDays 0 every recording's captures go,
// as a restart is where teaching in one sitting ends.
func (s *Store) Recover(captureDays int) error {
	projects, err := s.projects()
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range projects {
		metas, err := s.List(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, m := range metas {
			dir, _ := s.path(p, m.ID)
			// A yes to sending pictures was for the generation it was given to, which a
			// restart ended: it never carries over to the next.
			if err := os.Remove(filepath.Join(dir, "captures", "frames.confirmed")); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			if m.State == StateRecording {
				m.State = StateInterrupted
				m.EndedAt = s.now().UTC()
				if err := writeJSON(filepath.Join(dir, "meta.json"), m); err != nil {
					errs = append(errs, err)
					continue
				}
				if _, err := s.compile(dir, m); err != nil {
					errs = append(errs, err)
				}
			}
			if captureDays == 0 {
				errs = append(errs, s.dropCaptures(dir, m))
			}
		}
	}
	return errors.Join(errs...)
}

// dropCaptures deletes a recording's captures, its key with them, so its HMACs can no
// longer be checked against anything.
func (s *Store) dropCaptures(dir string, m Meta) error {
	if _, err := os.Stat(filepath.Join(dir, "captures")); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := os.RemoveAll(filepath.Join(dir, "captures")); err != nil {
		return err
	}
	m.CapturesGone = s.now().UTC()
	if err := writeJSON(filepath.Join(dir, "meta.json"), m); err != nil {
		return err
	}
	_, err := s.compile(dir, m)
	return err
}

// Sweep applies retention: captures go once they are captureDays old, and a trace no
// version cites goes after TraceRetention. A recording still recording is left alone.
// cited may be nil, when nothing can cite a trace yet.
func (s *Store) Sweep(captureDays int, cited func(event.ProjectID, string) bool) error {
	projects, err := s.projects()
	if err != nil {
		return err
	}
	now := s.now()
	var errs []error
	for _, p := range projects {
		metas, err := s.List(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, m := range metas {
			if m.State == StateRecording {
				continue
			}
			dir, _ := s.path(p, m.ID)
			if now.Sub(m.StartedAt) > TraceRetention && (cited == nil || !cited(p, m.ID)) {
				errs = append(errs, os.RemoveAll(dir))
				continue
			}
			if m.CapturesGone.IsZero() && now.Sub(m.StartedAt) >= time.Duration(captureDays)*24*time.Hour {
				errs = append(errs, s.dropCaptures(dir, m))
			}
		}
	}
	return errors.Join(errs...)
}

// Purge deletes one recording, captures and all.
func (s *Store) Purge(project event.ProjectID, id string) error {
	dir, err := s.path(project, id)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return os.RemoveAll(dir)
}

// Skills is the skill names a project's recordings are for.
func (s *Store) Skills(project event.ProjectID) ([]string, error) {
	metas, err := s.List(project)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range metas {
		if !slices.Contains(out, m.Skill) {
			out = append(out, m.Skill)
		}
	}
	return out, nil
}

// unref clears every capture reference an event holds.
func unref(e *Event) {
	e.FrameRef, e.ExcerptRef, e.ValueRef, e.OptionRef, e.ValueHMAC, e.HeadingRef = "", "", "", "", "", ""
	e.URLTemplateVars, e.Attrs = nil, nil
	if t := e.Target; t != nil {
		t.NameRef = ""
		for i := range t.Ancestors {
			t.Ancestors[i].NameRef = ""
		}
		if t.Row != nil {
			t.Row.CellsRef = ""
		}
	}
	if c := e.Context; c != nil {
		c.ValueRef, c.Refs = "", nil
	}
}

// DropCaptures ends the evidence retained for a recording while keeping its
// sanitised trace. The recorded-skill store calls this at accept/reject and at
// the end of the first trial when capture retention is zero.
func (s *Store) DropCaptures(project event.ProjectID, id string) error {
	dir, err := s.path(project, id)
	if err != nil {
		return err
	}
	var m Meta
	if err = readJSON(filepath.Join(dir, "meta.json"), &m); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if m.State == StateRecording {
		return errors.New("cannot drop captures while recording")
	}
	return s.dropCaptures(dir, m)
}
