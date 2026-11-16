package api

import (
	"context"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/ledger"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Generating a skill from a recording (TEACH-04): omni skill generate asks what the
// person confirms of what code proposed (mistakes, where to start, how typed values
// are filled, the account, the masked pictures), then has the daemon make the pending
// version. Both are a person's, with the token only a client at a terminal of its own
// holds, under the same grant as recording, which no remote client gets.

// Generator makes skills from recordings. It is an interface because the daemon
// imports this package.
type Generator interface {
	PrepareGenerate(ctx context.Context, project event.ProjectID, id string) (SkillGeneratePrep, error)
	Generate(ctx context.Context, project event.ProjectID, p SkillGenerateParams, spend GenSpend) (SkillGenerateResult, error)
}

// GenSpend holds a generation's one model call to the project's budget, as a
// session's calls are held, though it is no session's: Admit is asked just before the
// call, and Charge puts what it used in the day ledger, with no body.
type GenSpend struct {
	Admit  func(model string) error
	Charge func(u event.ModelUsage)
}

type (
	// SkillGeneratePrep is what a recording asks the person to confirm before a skill
	// is made from it. Every name in it is text from the page.
	SkillGeneratePrep struct {
		RecordingID string `json:"recordingId"`
		Skill       string `json:"skill"`
		Goal        string `json:"goal,omitempty"`
		State       string `json:"state"`
		// Start is the path the recording began at; Starts are later pages before the
		// account is chosen that the skill could start at instead.
		Start       string            `json:"start"`
		Starts      []SkillGenStep    `json:"starts,omitempty"`
		Mistakes    []int             `json:"mistakes,omitempty"`
		Proposed    []SkillGenStep    `json:"proposedMistakes,omitempty"`
		Derivations []SkillGenStep    `json:"derivations,omitempty"`
		Links       []SkillGenStep    `json:"links,omitempty"`
		Constants   []SkillGenStep    `json:"constants,omitempty"`
		Identity    *SkillGenIdentity `json:"identity,omitempty"`
		Frames      []SkillGenFrame   `json:"frames,omitempty"`
		PendingHash string            `json:"pendingHash,omitempty"`
		Pending     bool              `json:"pending"`
		Model       string            `json:"model,omitempty"`
		// ModelProblem is why no skill can be generated in this project yet.
		ModelProblem string `json:"modelProblem,omitempty"`
	}
	// SkillGenStep is one step of a recording a confirmation is about.
	SkillGenStep struct {
		Seq int `json:"seq"`
		// Field is the name of what the step acted on, or the path it went to.
		Field string `json:"field,omitempty"`
		// Tag is a derivation's, Reason a proposed mistake's; AfterSeq is a link's.
		Tag      string `json:"tag,omitempty"`
		Reason   string `json:"reason,omitempty"`
		AfterSeq int    `json:"afterSeq,omitempty"`
	}
	// SkillGenIdentity is the account a recording was about.
	SkillGenIdentity struct {
		ShownAs string `json:"shownAs"`
		Source  string `json:"source"`
		Bound   bool   `json:"bound"`
	}
	// SkillGenFrame is one masked keyframe, as a 0600 file the person can open.
	SkillGenFrame struct {
		Seq    int    `json:"seq"`
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	}
	// SkillGenerateParams is skill.generate: the person's confirmations, and go.
	SkillGenerateParams struct {
		SkillRecordRef
		Marks       []int          `json:"marks,omitempty"`
		StartAt     int            `json:"startAt,omitempty"`
		Links       []int          `json:"links,omitempty"`
		Constants   []int          `json:"constants,omitempty"`
		Derivations []SkillGenStep `json:"derivations,omitempty"`
		// ConfirmIdentity is the person saying the account is the one the skill is for.
		ConfirmIdentity bool `json:"confirmIdentity,omitempty"`
		// Frames are the hashes of the masked pictures the person looked at and agreed
		// to send, exactly as listed.
		Frames []string `json:"frames,omitempty"`
		// Replace is the person agreeing to replace a pending version already there.
		Replace     bool   `json:"replace,omitempty"`
		ReplaceHash string `json:"replaceHash,omitempty"`
	}
	// SkillGenerateResult is a pending version written.
	SkillGenerateResult struct {
		Dir        string   `json:"dir"`
		PlanHash   string   `json:"planHash"`
		Steps      int      `json:"steps"`
		Outputs    []string `json:"outputs,omitempty"`
		Questions  []string `json:"questions,omitempty"`
		SkillMD    string   `json:"skillMd"`
		FramesSent int      `json:"framesSent,omitempty"`
		Model      string   `json:"model"`
	}
)

func skillGenerateMethods() []method {
	return []method{
		def("skill.generate.prepare", grantRecord, (*call).skillGeneratePrepare),
		def("skill.generate", grantRecord, (*call).skillGenerate),
	}
}

func (c *call) generator() (Generator, error) {
	if c.s.cfg.Generator == nil {
		return nil, fail(rpcServerError, CodeRecordingOff, "recorded skills aren't available in this daemon")
	}
	return c.s.cfg.Generator, nil
}

func (c *call) skillGeneratePrepare(p SkillRecordRef) (SkillGeneratePrep, error) {
	g, err := c.generator()
	if err != nil {
		return SkillGeneratePrep{}, err
	}
	if err := c.recordPerson(p.Token); err != nil {
		return SkillGeneratePrep{}, err
	}
	project, err := c.recordProject(p.ProjectID, p.Path)
	if err != nil {
		return SkillGeneratePrep{}, err
	}
	prep, err := g.PrepareGenerate(c.ctx, project, p.RecordingID)
	if err == nil && prep.Pending {
		c.c.mu.Lock()
		if c.c.generateShown == nil {
			c.c.generateShown = map[string]string{}
		}
		if len(c.c.generateShown) >= maxSubscriptions {
			c.c.generateShown = map[string]string{}
		}
		c.c.generateShown[string(project)+"/"+p.RecordingID] = prep.PendingHash
		c.c.mu.Unlock()
	}
	return prep, err
}

func (c *call) skillGenerate(p SkillGenerateParams) (SkillGenerateResult, error) {
	g, err := c.generator()
	if err != nil {
		return SkillGenerateResult{}, err
	}
	if err := c.recordPerson(p.Token); err != nil {
		return SkillGenerateResult{}, err
	}
	project, err := c.recordProject(p.ProjectID, p.Path)
	if err != nil {
		return SkillGenerateResult{}, err
	}
	if p.Replace {
		c.c.mu.Lock()
		k := string(project) + "/" + p.RecordingID
		hash := c.c.generateShown[k]
		delete(c.c.generateShown, k)
		c.c.mu.Unlock()
		if hash == "" || p.ReplaceHash != hash {
			return SkillGenerateResult{}, fail(rpcServerError, CodeNotPermitted, "review the pending plan hash before replacing it")
		}
	}
	p.Token = ""
	return g.Generate(c.ctx, project, p, c.s.genSpend(c.ctx, project))
}

// genSpend is the budget a generation in project is held to: the day's limits, which
// every session's spending counts towards, and a dollar limit only for a model omni has
// a price for. A generation is one call, so a session's own limits have nothing yet to
// count.
func (s *Server) genSpend(ctx context.Context, project event.ProjectID) GenSpend {
	return GenSpend{
		Admit: func(model string) error {
			return s.admit(ctx, event.SessionMeta{ProjectID: project, Model: model}, admitGenerate)
		},
		Charge: func(u event.ModelUsage) {
			if s.cfg.Spend == nil {
				return
			}
			now := s.now()
			spend := ledger.DefaultPrices().BudgetSpend(u, now)
			if spend == (ledger.Spend{}) {
				return
			}
			if err := s.cfg.Spend.Add(breaker.Entry{At: now, Session: GenSession(project), Kind: breaker.KindSkillGenerator, Spend: spend}); err != nil {
				s.logf("skill generator in %s: add its call to the day's spending: %v", project, err)
			}
		},
	}
}

// GenSession is how the day ledger names a project's skill generator: it is no
// session, and its spending is the project's.
func GenSession(project event.ProjectID) string { return "skill-generator/" + string(project) }
