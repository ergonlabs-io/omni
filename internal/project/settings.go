package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

// settingsVersion is the shape of a record's settings. Version 0 is a record from
// before project settings, whose Defaults are migrated when it is read; 1 keeps them as
// TOML in Settings.
const settingsVersion = 1

var (
	// ErrSettingsChanged is a write of settings made against a revision that is no
	// longer the latest: someone else changed them in between, and writing over that
	// would lose it.
	ErrSettingsChanged = errors.New("project: settings changed since they were read")
	// ErrSettings marks settings that can't be taken. It wraps config's reasons.
	ErrSettings = errors.New("project: settings refused")
)

// migrate brings a record read from disk up to the current shape. Nothing is written:
// the next change to the record writes it in the new shape, and until then an older
// omni reading the same file still finds what it wrote.
func migrate(r *record) {
	if r.SettingsVersion == 0 {
		r.Settings = settingsFromDefaults(r.Defaults)
		r.SettingsVersion = settingsVersion
	}
	r.Defaults = defaultsOf(r.Settings, r.Defaults)
}

// settingsFromDefaults is the settings an old record's Defaults said. Policy and
// Budget were names nothing ever read, so they stay on Defaults, as they were, and say
// nothing here.
func settingsFromDefaults(d Defaults) string {
	var b strings.Builder
	if d.Bridge {
		b.WriteString("bridge = true\n")
	}
	if d.Nudge {
		b.WriteString("nudge = true\n")
	}
	if d.Model != "" {
		model, _ := json.Marshal(d.Model) // a TOML basic string is a JSON one
		fmt.Fprintf(&b, "\n[native]\nmodel = %s\n", model)
	}
	return b.String()
}

// defaultsOf is what the old Defaults field says, worked out from settings, so a
// client that only knows Defaults still reads what applies. Settings that don't check
// say nothing, which turns nothing on.
func defaultsOf(settings string, legacy Defaults) Defaults {
	d := Defaults{Policy: legacy.Policy, Budget: legacy.Budget}
	ps, err := config.ParseProjectSettings(settings)
	if err != nil {
		return d
	}
	d.Model, d.Nudge = ps.Model(), ps.Nudge()
	// The bridge is on unless the project turns it off.
	on, set := ps.BridgeSet()
	d.Bridge = on || !set
	return d
}

// withDefaults returns settings with what an Update's Defaults says, for a client of
// the old field: model, bridge and nudge become native.model, bridge and nudge. The
// rest of the settings stay as they are. A false bridge leaves the project to the
// default, which is on: an old client can't turn the bridge off this way.
func withDefaults(settings string, d Defaults) (string, error) {
	var err error
	set := func(key, value string, on bool) {
		if err != nil {
			return
		}
		if on {
			settings, err = config.SetProjectSetting(settings, key, value)
		} else {
			settings, err = config.UnsetProjectSetting(settings, key)
		}
	}
	model, _ := json.Marshal(d.Model)
	set("native.model", string(model), d.Model != "")
	set("bridge", "true", d.Bridge)
	set("nudge", "true", d.Nudge)
	return settings, err
}

// Settings returns a project's settings, checked, with the record's revision.
func (s *Store) Settings(id event.ProjectID) (*config.ProjectSettings, Project, error) {
	p, err := s.Get(id)
	if err != nil {
		return nil, Project{}, err
	}
	ps, err := config.ParseProjectSettings(p.Settings)
	if err != nil {
		return nil, p, fmt.Errorf("%w: %w", ErrSettings, err)
	}
	return ps, p, nil
}

// SetSettings replaces a project's settings with text, which must check, and returns
// the project. ifRev is the SettingsRev the text was made from, so a change someone
// else made in between isn't written over: anything else is ErrSettingsChanged. A
// negative ifRev writes whatever is there. The record is replaced in one step, with
// the same permissions as any.
func (s *Store) SetSettings(id event.ProjectID, text string, ifRev int64) (Project, error) {
	path, err := s.file(id)
	if err != nil {
		return Project{}, err
	}
	if err := s.CheckSettings(text); err != nil {
		return Project{}, err
	}
	release, err := s.exclusive()
	if err != nil {
		return Project{}, err
	}
	defer release()
	r, err := readRecord(path)
	if errors.Is(err, os.ErrNotExist) {
		return Project{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Project{}, err
	}
	if ifRev >= 0 && ifRev != r.SettingsRev {
		return Project{}, fmt.Errorf("%w: at revision %d, not %d", ErrSettingsChanged, r.SettingsRev, ifRev)
	}
	r.Settings = text
	r.SettingsRev++
	r.Defaults = defaultsOf(text, r.Defaults)
	if err := s.write(r); err != nil {
		return Project{}, err
	}
	return r.Project, nil
}

// CheckSettings says whether text could be a project's settings here: what config
// checks, and that every sandbox.writable folder is one a project could be given.
func (s *Store) CheckSettings(text string) error {
	ps, err := config.ParseProjectSettings(text)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSettings, err)
	}
	for _, w := range ps.Writable() {
		if err := s.checkWritable(w); err != nil {
			return fmt.Errorf("%w: sandbox.writable %q: %w", ErrSettings, w, err)
		}
	}
	return nil
}

// checkWritable refuses a folder too broad to grant, and omni's own home, which a
// session must never write.
func (s *Store) checkWritable(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("not an absolute path")
	}
	canon, err := Canonical(path)
	if err != nil {
		return err
	}
	if s.tooBroad(canon) {
		return errors.New("the home folder, the root or a folder holding either is too broad to write")
	}
	omniHome, err := Canonical(filepath.Dir(s.dir))
	if err == nil && (contains(canon, omniHome) || contains(omniHome, canon)) {
		return errors.New("omni's own home is never writable")
	}
	return nil
}

// Writable returns a project's sandbox.writable folders, made canonical, as session
// folders. Settings that don't check give none.
func Writable(ps *config.ProjectSettings) ([]event.Folder, error) {
	var out []event.Folder
	for _, w := range ps.Writable() {
		canon, err := Canonical(w)
		if err != nil {
			return nil, fmt.Errorf("project: sandbox.writable %q: %w", w, err)
		}
		out = append(out, event.Folder{Path: canon, Access: event.AccessRW})
	}
	return out, nil
}

// Change is one entry in a project's settings log: who changed what, and what that
// loosened, if anything.
type Change struct {
	SharingBefore []event.SharingEntry `json:"sharingBefore,omitempty"`
	SharingAfter  []event.SharingEntry `json:"sharingAfter,omitempty"`
	AtMs          int64                `json:"atMs"`
	// By is the client, or "omni" for the CLI.
	By string `json:"by"`
	// Method is the call that changed them.
	Method   string             `json:"method"`
	Rev      int64              `json:"rev"`
	Loosened []config.Loosening `json:"loosened,omitempty"`
	// Confirmed says a person confirmed what was loosened.
	Confirmed bool `json:"confirmed,omitempty"`
}

// maxHistory is how big a project's settings log grows before it starts again, with
// the latest entry first.
const maxHistory = 1 << 20

// LogChange adds an entry to a project's settings log, next to its record. A log
// that can't be written fails the call, as a loosening nobody can trace back is what
// it is there to prevent.
func (s *Store) LogChange(id event.ProjectID, c Change) error {
	path, err := s.historyFile(id)
	if err != nil {
		return err
	}
	if c.AtMs == 0 {
		c.AtMs = s.now().UnixMilli()
	}
	line, err := json.Marshal(c)
	if err != nil {
		return err
	}
	release, err := s.exclusive()
	if err != nil {
		return err
	}
	defer release()
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if fi, err := os.Stat(path); err == nil && fi.Size() > maxHistory {
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// History returns a project's settings log, oldest first.
func (s *Store) History(id event.ProjectID) ([]Change, error) {
	path, err := s.historyFile(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []Change{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Change{}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var c Change
		if json.Unmarshal([]byte(line), &c) == nil {
			out = append(out, c)
		}
	}
	return out, nil
}

// historyFile is where a project's settings log lives. Its name doesn't end in .json,
// so records never reads it as a project.
func (s *Store) historyFile(id event.ProjectID) (string, error) {
	path, err := s.file(id)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(path, ".json") + ".settings.log", nil
}

// projectTargets are the places a project's read_only rules name. A relative rule
// names the same path in each of the project's read-write folders, and an absolute one
// has to fall inside one of them. Either way the check is the one a repo's rules get,
// so no rule leads out by a link. What can't be a rule is ignored, and said so.
func projectTargets(sp *speller, base []event.Folder, rules []string, ignored *ignoredRules) ([]rulePlace, error) {
	if over := len(rules) - maxRules; over > 0 {
		ignored.add(over, fmt.Sprintf("project settings: only the first %d of %d read_only rules were read", maxRules, len(rules)))
		rules = rules[:maxRules]
	}
	var targets []rulePlace
	for _, f := range base {
		if f.Access != event.AccessRW {
			continue
		}
		folder, err := sp.canonical(f.Path)
		if err != nil {
			return nil, err
		}
		for _, rule := range rules {
			rel := rule
			if filepath.IsAbs(rule) {
				canon, err := sp.canonical(filepath.Clean(rule))
				if err != nil || !contains(folder, canon) || canon == folder {
					if err == nil && canon == folder {
						targets = append(targets, rulePlace{path: folder})
					}
					continue
				}
				if rel, err = filepath.Rel(folder, canon); err != nil {
					continue
				}
			}
			target, err := ruleTarget(sp, folder, rel)
			if err != nil {
				ignored.add(1, fmt.Sprintf("project settings: read_only %q in %s: %v", clip(rule), folder, err))
				continue
			}
			targets = append(targets, target)
		}
	}
	return targets, nil
}

// NarrowProject applies a project's read_only rules to a session's folders, on top of
// what Narrow did with the repos': these only ever add read-only places, so a project
// can make more read-only and never less. base is the project's folders, which
// relative rules are read against.
func NarrowProject(folders, base []event.Folder, rules []string) ([]event.Folder, string, error) {
	if len(rules) == 0 {
		return folders, "", nil
	}
	out := slices.Clone(folders)
	at := placesIn(out)
	sp := newSpeller()
	var ignored ignoredRules
	targets, err := projectTargets(sp, base, rules, &ignored)
	if err != nil {
		return nil, "", err
	}
	for _, target := range targets {
		out = setReadOnly(out, at, target.path)
		out = holdName(out, target.name)
	}
	return out, ignored.notice(), nil
}

// NarrowGrantProject applies a project's read_only rules to a folder grant, as
// NarrowGrant does a repo's, so a grant can't undo them either.
func NarrowGrantProject(g event.FolderGrant, base []event.Folder, rules []string) (event.FolderGrant, string, error) {
	if g.Access != event.AccessRW || len(rules) == 0 {
		return g, "", nil
	}
	sp := newSpeller()
	var ignored ignoredRules
	targets, err := projectTargets(sp, append(slices.Clone(base), event.Folder{Path: g.Path, Access: event.AccessRW}), rules, &ignored)
	if err != nil {
		return event.FolderGrant{}, "", err
	}
	for _, target := range targets {
		switch {
		case contains(target.path, g.Path):
			g.Access = event.AccessRO
		case contains(g.Path, target.path):
			g.ReadOnly = append(g.ReadOnly, target.path)
		}
		if target.name != "" && contains(g.Path, target.name) {
			g.Names = append(g.Names, target.name)
		}
	}
	if g.Access == event.AccessRO {
		g.ReadOnly, g.Names = nil, nil
	}
	slices.Sort(g.ReadOnly)
	g.ReadOnly = slices.Compact(g.ReadOnly)
	slices.Sort(g.Names)
	g.Names = slices.Compact(g.Names)
	return g, ignored.notice(), nil
}
