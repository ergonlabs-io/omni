package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Projects holds the operations behind the client protocol that concern projects
// and the folders sessions get. Each one maps to a single protocol method. A
// clientKey is the client's identity with its clientMsgId, which is what makes a
// retry find the first attempt.
type Projects struct {
	validateSharing func(entries, previous []event.SharingEntry) error
	projects        *project.Store
	sessions        sessionlog.Store
	// Purge deletes what else a removed project kept: its recordings and its skills'
	// identity keys. Nil keeps nothing else.
	Purge        func(event.ProjectID) error
	PurgeContext func(context.Context, event.ProjectID) error
	// live returns the writer of a running session. A running session's log
	// belongs to its writer, so a nil result means nothing is running it.
	live func(event.SessionID) sessionlog.Writer
	// DefaultModel is the model of a new session in a project that nothing else names
	// one for, and whether the project's settings chose it. May be nil.
	DefaultModel func(event.ProjectID) (string, bool)
	// Network says whether a native session in a project starts with its commands'
	// network on: sandbox.network as config has it, with omni.conf's off a floor no
	// project lifts. Nil, or an error, starts it off.
	Network func(event.ProjectID) (bool, error)
	// Browsers are the projects' browsers and profiles.
	Browsers Browsers
	// Config loads what a native session in a project runs with, for project.config.
	// Nil loads it from the home with no -c.
	Config func(event.ProjectID) (*config.Effective, error)
	// Org is the organization's policy as it is now, which binds the folders a session
	// gets and grants. Nil is this device's.
	Org  func() org.Status
	home string
}

// orgPolicy is the organization's policy now, or why there is none a session can run
// under: an enrolled device with no policy it can trust starts nothing.
func (s *Projects) orgPolicy() (*org.Policy, error) {
	src := s.Org
	if src == nil {
		src = func() org.Status { return org.Load(org.System(s.home)) }
	}
	st := src()
	if st.Err != nil {
		return nil, st.Err
	}
	return st.Policy, nil
}

// NewProjects returns the operations for an omni home. live may be nil.
func NewProjects(home string, live func(event.SessionID) sessionlog.Writer) *Projects {
	if live == nil {
		live = func(event.SessionID) sessionlog.Writer { return nil }
	}
	return &Projects{
		projects: project.NewStore(home),
		sessions: sessionlog.NewStore(filepath.Join(home, "sessions")),
		live:     live,
		Browsers: Browsers{home: home},
		home:     home,
	}
}

// ListProjects returns up to limit projects after cursor, oldest first, and the
// cursor for the next page, which is empty on the last one. A limit of zero or
// less means no limit, and cursor is empty for the first page.
func (s *Projects) ListProjects(limit int, cursor string) ([]project.Project, string, error) {
	projects, err := s.projects.List()
	if err != nil {
		return nil, "", err
	}
	if cursor != "" {
		i := slices.IndexFunc(projects, func(p project.Project) bool { return string(p.ID) == cursor })
		if i < 0 {
			return nil, "", fmt.Errorf("%w cursor %q", project.ErrInvalid, cursor)
		}
		projects = projects[i+1:]
	}
	if limit <= 0 || limit >= len(projects) {
		return projects, "", nil
	}
	projects = projects[:limit]
	return projects, string(projects[limit-1].ID), nil
}

// GetProject returns a project by ID.
func (s *Projects) GetProject(id event.ProjectID) (project.Project, error) {
	return s.projects.Get(id)
}

// ResolveProject returns the project containing path, or nil if none does. It
// never creates one: only starting a session does that.
func (s *Projects) ResolveProject(path string) (*project.Project, error) {
	p, ok, err := s.projects.Resolve(path)
	if err != nil || !ok {
		return nil, err
	}
	return &p, nil
}

// CreateProject makes a project.
func (s *Projects) CreateProject(clientKey, name string, folders []event.Folder) (project.Project, error) {
	if clientKey == "" {
		return project.Project{}, errors.New("daemon: project.create needs a client key")
	}
	return s.projects.Create(clientKey, name, folders)
}

// RemoveProject deletes a project once no session belongs to it, and its browser
// profile before it. A session stores its project's ID, so deleting the project under
// one would leave it naming nothing.
func (s *Projects) RemoveProject(ctx context.Context, id event.ProjectID) error {
	if _, err := s.projects.Get(id); err != nil {
		return err
	}
	left, err := s.sessions.List(ctx, event.SessionFilter{ProjectID: id})
	if err != nil {
		return err
	}
	if n := len(left); n > 0 {
		return fmt.Errorf("%w: %s still has %d sessions, so it can't be removed: delete them first", project.ErrHasSessions, id, n)
	}
	return s.Browsers.Retire(id, func() error {
		// What it kept goes first: a purge that fails leaves the project there, so the
		// removal can be tried again and nothing is left with no project to find it by.
		if s.PurgeContext != nil {
			if err := s.PurgeContext(ctx, id); err != nil {
				return err
			}
		} else if s.Purge != nil {
			if err := s.Purge(id); err != nil {
				return err
			}
		}
		return s.projects.Remove(id)
	})
}

// ClearBrowser deletes a project's browser profile, and keeps the project. Its
// browser starts again, signed out of everything, when a session next uses it.
func (s *Projects) ClearBrowser(id event.ProjectID) error {
	if _, err := s.projects.Get(id); err != nil {
		return err
	}
	return s.Browsers.Clear(id)
}

// PlanSession works out the session to start: in meta.ProjectID or, if that is
// empty, in the project path resolves to, which is created if there is none. The
// session gets a copy of the project's folders, less whatever the repos in them
// narrow away, and the project's default model if it names none. It returns the
// meta to pass to StartSession and the notice that goes with it.
//
// Nothing here is a session yet, so losing a race to start one wastes only this.
// It reads repos, so it mustn't run under anything other sessions wait for.
func (s *Projects) PlanSession(meta event.SessionMeta, path string) (event.SessionMeta, string, error) {
	var p project.Project
	var err error
	switch {
	case meta.ProjectID != "":
		p, err = s.projects.Get(meta.ProjectID)
	case path != "":
		p, err = s.projects.ResolveOrCreate(path)
	default:
		err = errors.New("daemon: a session needs a project or a path")
	}
	if err != nil {
		return event.SessionMeta{}, "", err
	}
	// Settings that don't check refuse the session: they are a person's, and going on
	// without them could run it with less care than they asked for.
	settings, err := config.ParseProjectSettings(p.Settings)
	if err != nil {
		return event.SessionMeta{}, "", fmt.Errorf("%w: project %s: %w", project.ErrSettings, p.Name, err)
	}
	orgPolicy, err := s.orgPolicy()
	if err != nil {
		return event.SessionMeta{}, "", err
	}
	folders, err := project.SessionFolders(p, path)
	if err != nil {
		return event.SessionMeta{}, "", err
	}
	// Folders the project's settings make writable go in before the repos' rules, so
	// a repo among them still has its say.
	writable, err := project.Writable(settings)
	if err != nil {
		return event.SessionMeta{}, "", err
	}
	// One the org doesn't let sessions write isn't added at all.
	writable = project.OrgWritableOnly(writable, orgPolicy)
	for _, w := range writable {
		if !slices.ContainsFunc(folders, func(f event.Folder) bool { return f.Path == w.Path }) {
			folders = append(folders, w)
		}
	}
	folders, ignored, err := project.Narrow(folders)
	if err != nil {
		return event.SessionMeta{}, "", err
	}
	if folders, err = project.NarrowLinked(folders, path); err != nil {
		return event.SessionMeta{}, "", err
	}
	folders, ignoredProject, err := project.NarrowProject(folders, p.Folders, settings.ReadOnly())
	if err != nil {
		return event.SessionMeta{}, "", err
	}
	if ignored == "" {
		ignored = ignoredProject
	} else if ignoredProject != "" {
		ignored += "; " + ignoredProject
	}
	// Last, so nothing above can give back what the org's policy takes.
	folders, ignoredOrg, err := project.NarrowOrg(folders, p.Folders, orgPolicy)
	if err != nil {
		return event.SessionMeta{}, "", err
	}
	if ignored == "" {
		ignored = ignoredOrg
	} else if ignoredOrg != "" {
		ignored += "; " + ignoredOrg
	}
	// A project from before the refusal can still hold a folder no session may write.
	folders, held := s.projects.KeepFromWriting(folders)
	if ignored == "" {
		ignored = held
	} else if held != "" {
		ignored += "; " + held
	}

	meta.ProjectID = p.ID
	meta.Folders = folders
	if meta.Model == "" && s.DefaultModel != nil {
		model, fromProject := s.DefaultModel(p.ID)
		meta.Model = model
		if fromProject && model != "" {
			meta.ModelFrom = event.ModelFromProject
		}
	}
	if meta.Model == "" && settings.Model() != "" {
		// A daemon with no config to ask still has the project's word.
		meta.Model, meta.ModelFrom = settings.Model(), event.ModelFromProject
	}
	return meta, ignored, nil
}

// StartSession creates the session PlanSession worked out, with its notice, if
// any, as the first thing in its log. The caller owns the returned log and lease.
func (s *Projects) StartSession(ctx context.Context, meta event.SessionMeta, ignored string) (sessionlog.Log, sessionlog.Lease, error) {
	network := false
	if meta.Kind == event.SessionKind("native") && meta.ProjectID != "" && s.Network != nil {
		on, err := s.Network(meta.ProjectID)
		if err != nil {
			return nil, nil, err
		}
		network = on
	}
	log, lease, err := s.sessions.Create(ctx, meta)
	if err != nil {
		return nil, nil, err
	}
	var items []event.Item
	if ignored != "" {
		items = append(items, event.Item{Body: event.Notice{Level: "warn", Code: "repo_rule_ignored", Text: ignored}})
	}
	if network {
		// What a person would do with session.grantNetwork as it starts, said once for
		// every session in the project. A session's commands get the network from
		// their first, and the session's own grants change it from there.
		items = append(items,
			event.Item{Body: event.Notice{Level: "info", Code: "project_network_on", Text: "sandbox.network in this project's settings starts this session with its commands' network on"}},
			event.Item{Body: event.NetworkGrant{Allow: true}})
	}
	for _, item := range items {
		id, err := randomItemID()
		if err == nil {
			item.ID = id
			_, err = log.Append(ctx, lease.Epoch(), item)
		}
		if err != nil {
			return nil, nil, errors.Join(err, log.Close(), lease.Release())
		}
	}
	return log, lease, nil
}

// GrantFolder gives a session a folder and returns the seq of the grant, with no
// regard to the session's taint: the protocol's session.grantFolder plans with
// PlanFolderGrant and writes the plan itself, checked against the taint.
// It reads repos, so it mustn't run under anything other sessions wait for.
func (s *Projects) GrantFolder(ctx context.Context, id event.SessionID, clientKey, path string, access event.FolderAccess) (uint64, error) {
	plan, err := s.PlanFolderGrant(ctx, id, clientKey, path, access)
	if err != nil || plan.Seq != 0 {
		return plan.Seq, err
	}
	if plan.Notice != nil {
		if _, err := s.append(ctx, id, clientKey+"/notice", *plan.Notice); err != nil {
			return 0, err
		}
	}
	return s.append(ctx, id, clientKey, plan.Grant)
}

// PlanFolderGrant works out the grant that gives a session a folder. It goes to
// the log and nowhere else: not the session's meta, which a prefix could be built
// from, and not the project, which other sessions copy from. The repo's own rules
// narrow it as they would a session starting there, so the access logged can be
// less than the access asked for.
// It reads repos, so it mustn't run under anything other sessions wait for.
func (s *Projects) PlanFolderGrant(ctx context.Context, id event.SessionID, clientKey, path string, access event.FolderAccess) (api.FolderGrantPlan, error) {
	if clientKey == "" {
		return api.FolderGrantPlan{}, errors.New("daemon: session.grantFolder needs a client key")
	}
	if access != event.AccessRW && access != event.AccessRO {
		return api.FolderGrantPlan{}, fmt.Errorf("%w access %q", project.ErrInvalid, access)
	}
	if !filepath.IsAbs(path) {
		return api.FolderGrantPlan{}, fmt.Errorf("%w folder %q: not an absolute path", project.ErrInvalid, path)
	}
	path, err := project.Canonical(path)
	if err != nil {
		return api.FolderGrantPlan{}, err
	}
	if access == event.AccessRW {
		if err := s.projects.TooBroadToWrite(path); err != nil {
			return api.FolderGrantPlan{}, err
		}
	}
	// The item ID comes from the key, so a retry can be recognised in the log
	// however long ago the first attempt was.
	sum := sha256.Sum256([]byte(clientKey))
	itemID := event.ItemID(sessionlog.ClientItemPrefix + "grant_" + hex.EncodeToString(sum[:16]))
	meta, err := s.sessions.Get(ctx, id)
	if err != nil {
		return api.FolderGrantPlan{}, err
	}
	var grants []event.Entry
	var granted uint64
	err = s.sessions.Walk(ctx, id, 0, func(l sessionlog.Line) error {
		if granted == 0 && l.ID == itemID {
			granted = l.Seq
		}
		if l.Kind != event.KindFolderGrant {
			return nil
		}
		e, err := l.Entry()
		if err == nil {
			grants = append(grants, e)
		}
		return err
	})
	if err != nil {
		return api.FolderGrantPlan{}, err
	}
	// Found before the repo is read, because the repo may have changed since, and
	// a retry gets the first grant whatever it says now.
	if granted != 0 {
		return api.FolderGrantPlan{Seq: granted}, nil
	}
	have := project.WithGrants(meta.Folders, grants)
	grant, ignored, err := project.NarrowGrant(have, event.FolderGrant{Path: path, Access: access})
	if err != nil {
		return api.FolderGrantPlan{}, err
	}
	// The project's own read_only rules hold a grant too, as a repo's do.
	if meta.ProjectID != "" {
		if ps, p, err := s.projects.Settings(meta.ProjectID); err == nil {
			var more string
			if grant, more, err = project.NarrowGrantProject(grant, p.Folders, ps.ReadOnly()); err != nil {
				return api.FolderGrantPlan{}, err
			}
			if ignored == "" {
				ignored = more
			} else if more != "" {
				ignored += "; " + more
			}
		} else if !errors.Is(err, project.ErrNotFound) {
			return api.FolderGrantPlan{}, err
		}
	}
	// And the org's, which nothing a grant says can undo.
	orgPolicy, err := s.orgPolicy()
	if err != nil {
		return api.FolderGrantPlan{}, err
	}
	base := meta.Folders
	if meta.ProjectID != "" {
		if p, err := s.projects.Get(meta.ProjectID); err == nil {
			base = p.Folders
		}
	}
	grant, more, err := project.NarrowGrantOrg(grant, base, orgPolicy)
	if err != nil {
		return api.FolderGrantPlan{}, err
	}
	if ignored == "" {
		ignored = more
	} else if more != "" {
		ignored += "; " + more
	}
	plan := api.FolderGrantPlan{
		Grant:  event.Item{ID: itemID, Body: grant},
		Widens: project.Widens(have, grant),
	}
	if len(grants) > 0 {
		plan.After = grants[len(grants)-1].Seq
	}
	if ignored != "" {
		noticeID, err := randomItemID()
		if err != nil {
			return api.FolderGrantPlan{}, err
		}
		plan.Notice = &event.Item{ID: noticeID, Body: event.Notice{Level: "warn", Code: "repo_rule_ignored", Text: ignored}}
	}
	return plan, nil
}

// append writes an item through the session's writer, or if nothing is running it,
// to its log.
func (s *Projects) append(ctx context.Context, id event.SessionID, clientKey string, item event.Item) (uint64, error) {
	if w := s.live(id); w != nil {
		return w.Submit(ctx, clientKey, item)
	}
	return s.appendOnce(ctx, id, item)
}

// appendOnce writes an item to a session nothing is running, unless the log
// already has it. It fails if something took the session's lease in the meantime.
func (s *Projects) appendOnce(ctx context.Context, id event.SessionID, item event.Item) (uint64, error) {
	lease, err := s.sessions.Acquire(ctx, id)
	if err != nil {
		return 0, err
	}
	defer lease.Release()
	log, err := s.sessions.Open(ctx, id)
	if err != nil {
		return 0, err
	}
	defer log.Close()
	var first uint64
	err = s.sessions.Walk(ctx, id, 0, func(l sessionlog.Line) error {
		if first == 0 && l.ID == item.ID {
			first = l.Seq
		}
		return nil
	})
	if err != nil || first != 0 {
		return first, err
	}
	e, err := log.Append(ctx, lease.Epoch(), item)
	if err != nil {
		return 0, err
	}
	return e.Seq, nil
}

func randomItemID() (event.ItemID, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return event.ItemID("itm_" + hex.EncodeToString(b[:])), nil
}

// ProjectPolicy is the policy rules in a project's settings, and what to call them. A
// project that is gone has none. Settings that don't check are an error, as rules
// that can't be read can't be followed.
func (s *Projects) ProjectPolicy(id event.ProjectID) ([]string, string, error) {
	ps, p, err := s.projects.Settings(id)
	if errors.Is(err, project.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return ps.Policy(), config.ProjectSource(p.Name, string(p.ID)), nil
}

// SetSharingValidator installs the daemon-owned audience resolver.
func (s *Projects) SetSharingValidator(check func(entries, previous []event.SharingEntry) error) {
	s.validateSharing = check
}
