package loop

import (
	"fmt"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/skills"
)

const (
	skillsItem = "context:skills:"
	skillUsage = "usage:skills:"
)

// noSkills is what the model is told when skills it was told about have gone.
const noSkills = "This project has no skills any more."

// refreshSkills tells the model what skills the project has. Like instructions they
// are advice, so nothing about them can stop a turn. The block goes in the tail, which
// is why a session's skills can change without touching its prefix, and a repository
// can't reach a session's cache by adding one.
func (s *Session) refreshSkills(turn event.TurnID, entries []event.Entry, suffix string) error {
	dirs, root, err := projectDirs(s.workspace)
	if err != nil {
		_, err := s.notify(turn, "warn", NoticeSkills, "could not look for skills: "+err.Error())
		return err
	}
	found := skills.Load(skills.Options{
		Dirs:      dirs,
		Root:      root,
		Allowed:   s.cfg.Sandbox.CheckRead,
		MaxSkills: s.lim.MaxSkills,
		MaxBytes:  s.lim.MaxSkillBytes,
	})
	s.skills.Store(&found)

	if warning := found.Warning(); warning != "" && warning != lastNotice(entries, NoticeSkills) {
		if _, err := s.notify(turn, "warn", NoticeSkills, warning); err != nil {
			return err
		}
	}
	text := found.Text
	before := prior(entries, skillsItem)
	if text == "" {
		if before == "" {
			return nil
		}
		text = noSkills
	}
	if before == text {
		return nil
	}
	if err := s.block(turn, entries, skillsItem, suffix, text); err != nil {
		return err
	}
	usage := found.Usage()
	usage.NameBytes = int64(len(text))
	return s.reportSkills(turn, event.ItemID(skillUsage+suffix), usage)
}

func (s *Session) reportSkills(turn event.TurnID, id event.ItemID, usage event.SchemaUsage) error {
	_, err := s.add(turn, id, event.Usage{Scope: ledger.SchemaScope, Schemas: []event.SchemaUsage{usage}})
	return err
}

// lastNotice is the text of the latest notice with this code.
func lastNotice(entries []event.Entry, code string) string {
	for i := len(entries) - 1; i >= 0; i-- {
		if n, ok := entries[i].Item.Body.(event.Notice); ok && n.Code == code {
			return n.Text
		}
	}
	return ""
}

// skillReads is what the read tool tells about a file. A read of a listed skill's file
// is that skill being loaded, and it has been through everything any read goes through
// by the time this hears of it.
type skillReads struct{ s *Session }

func (r skillReads) Observe(path string, data []byte) {
	r.s.ledger.Observe(path, data)
	r.s.skillRead(path, data)
}

// skillRead logs a skill's body reaching the model, and what that cost. This is the
// one place a body enters a session, so it's where taint would be set for a skill that
// should carry it: see skills.Skill.Origin. A project's skill doesn't. It is the
// repository's text, as AGENTS.md is, and taint is about what other sessions sent.
func (s *Session) skillRead(path string, data []byte) {
	catalog := s.skills.Load()
	if catalog == nil || len(catalog.Skills) == 0 {
		return
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return
	}
	skill, ok := catalog.Find(real)
	if !ok {
		return
	}
	var turn event.TurnID
	s.mu.Lock()
	if s.turn != nil {
		turn = s.turn.id
	}
	s.mu.Unlock()
	// A log that can't be written has already failed the session, and read's own
	// result will say so.
	if _, err := s.notify(turn, "info", NoticeSkillLoaded, fmt.Sprintf("loaded skill %s from %s", skill.Name, skill.Path)); err != nil {
		return
	}
	usage := catalog.Usage()
	usage.LoadedBytes = int64(len(data))
	_ = s.reportSkills(turn, event.ItemID(skillUsage+randomID()), usage)
}
