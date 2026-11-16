package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

type SkillScrubPrep struct {
	Versions []skillstore.ScrubVersion `json:"versions"`
	Hash     string                    `json:"hash"`
}
type skillScrubShown struct {
	project  event.ProjectID
	session  event.SessionID
	hash     string
	versions []skillstore.ScrubVersion
}

func scrubHash(project event.ProjectID, p ScrubParams, versions []skillstore.ScrubVersion) string {
	b, _ := json.Marshal(struct {
		Project  event.ProjectID
		Session  event.SessionID
		Secret   string
		Versions []skillstore.ScrubVersion
	}{project, p.SessionID, p.Secret, versions})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (c *call) skillScrubPrepare(p ScrubParams) (SkillScrubPrep, error) {
	if err := c.recordPerson(p.Token); err != nil {
		return SkillScrubPrep{}, err
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return SkillScrubPrep{}, err
	}
	if len(p.Secret) < minSecret {
		return SkillScrubPrep{}, invalidParams("a secret must be at least %d characters", minSecret)
	}
	versions := []skillstore.ScrubVersion{}
	if c.s.cfg.Skills != nil && meta.ProjectID != "" {
		versions, err = c.s.cfg.Skills.PrepareScrub(meta.ProjectID, p.Secret)
		if err != nil {
			return SkillScrubPrep{}, err
		}
	}
	hash := scrubHash(meta.ProjectID, p, versions)
	c.c.mu.Lock()
	c.c.skillScrub = &skillScrubShown{project: meta.ProjectID, session: p.SessionID, hash: hash, versions: versions}
	c.c.mu.Unlock()
	return SkillScrubPrep{versions, hash}, nil
}
func (c *call) checkSkillScrub(project event.ProjectID, p ScrubParams) ([]skillstore.ScrubVersion, error) {
	if c.s.cfg.Skills == nil || project == "" {
		return nil, nil
	}
	targets, err := c.s.cfg.Skills.PrepareScrub(project, p.Secret)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return targets, nil
	}
	if err = c.recordPerson(p.Token); err != nil {
		return nil, err
	}
	c.c.mu.Lock()
	shown := c.c.skillScrub
	c.c.skillScrub = nil
	c.c.mu.Unlock()
	if shown == nil || shown.project != project || shown.session != p.SessionID || shown.hash != p.SkillHash || p.SkillHash != scrubHash(project, p, targets) {
		return nil, fail(rpcServerError, CodeNotPermitted, "review the affected recorded-skill version hashes before scrubbing them")
	}
	return shown.versions, nil
}
