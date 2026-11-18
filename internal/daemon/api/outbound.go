package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Notice codes of the outbound checks. A refusal shares message_refused with the
// delivery guards, as it is the same thing to the sender.
const (
	noticeMessageRefused  = "message_refused"
	noticeMessageRedacted = "message_redacted"
)

// DefaultMessageBytes is budget.message_max_bytes when nobody set it.
const DefaultMessageBytes = config.MessageBytesCeiling

// outbound is a message that passed the outbound checks, as it will go.
type outbound struct {
	env      inbox.Envelope
	redacted []tools.SecretFound
}

// checkOutbound runs the checks every message between sessions passes, whatever any
// policy said about sending it: size, the paths it refers to, and the secrets in it.
// They are the daemon's, and deterministic, so a policy that lets a session send
// without asking a person skips the person and never these. A refusal is said to the
// sender and written to its log and the daemon's, with both session IDs, and nothing
// reaches the recipient. A redaction is said to the sender by kind and count, and no
// log is given the secret.
func (s *Server) checkOutbound(ctx context.Context, from *live, sender, target event.SessionMeta, targetView *fold, env inbox.Envelope) (outbound, error) {
	known := s.knownSecrets()
	refuse := func(reason string) (outbound, error) {
		// A reason can quote a ref, and a ref is the sender's words.
		text, _ := tools.RedactOutbound(fmt.Sprintf("message %s from %s to %s refused: %s", env.MessageID, sender.ID, target.ID, reason), known)
		notice := event.Notice{Level: "error", Code: noticeMessageRefused, Text: text}
		id := itemIDFor("outbound-refused\x00" + string(sender.ID) + "\x00" + string(target.ID) + "\x00" + env.MessageID)
		if _, err := from.w.once(ctx, event.Item{ID: id, Body: notice}, guardNone); err != nil {
			return outbound{}, err
		}
		s.logf("peer delivery refused: %s", text)
		return outbound{}, final(errors.New(text))
	}

	reason, err := s.outboundRefusal(from, sender, target, targetView, env)
	if err != nil {
		return outbound{}, err
	}
	if reason != "" {
		return refuse(reason)
	}

	p, err := s.orgRedaction()
	if err != nil {
		return refuse(orgUnreadable(err))
	}
	out, found := redactEnvelopeBy(env, orgRedactor(p, known))
	if len(found) == 0 {
		return outbound{env: env}, nil
	}
	what := tools.DescribeSecrets(found)
	text := fmt.Sprintf("secrets taken out of message %s from %s to %s before it went: %s", env.MessageID, sender.ID, target.ID, what)
	id := itemIDFor("outbound-redacted\x00" + string(sender.ID) + "\x00" + string(target.ID) + "\x00" + env.MessageID)
	if _, err := from.w.once(ctx, event.Item{ID: id, Body: event.Notice{Level: "warning", Code: noticeMessageRedacted, Text: text}}, guardNone); err != nil {
		return outbound{}, err
	}
	s.logf("peer delivery redacted: %s", text)
	return outbound{env: out, redacted: found}, nil
}

// outboundRefusal is why checkOutbound would refuse env, or "", with nothing
// written anywhere: a saved answer that would be refused goes live instead, and
// nobody hears of it.
func (s *Server) outboundRefusal(from *live, sender, target event.SessionMeta, targetView *fold, env inbox.Envelope) (string, error) {
	limit, err := s.messageLimit()
	if err != nil {
		return err.Error(), nil
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return "", err
	}
	if int64(len(raw)) > limit {
		return fmt.Sprintf("it is %d bytes encoded, over budget.message_max_bytes=%d: send less, or refer to a file the recipient can read", len(raw), limit), nil
	}
	senderFolders := project.WithGrants(sender.Folders, from.w.view().grants)
	targetFolders := project.WithGrants(target.Folders, targetView.grants)
	refs := slices.Clone(env.Metadata.Refs)
	for _, v := range env.Metadata.Artifacts {
		refs = append(refs, v.Refs...)
	}
	p, err := s.orgRedaction()
	if err != nil {
		return orgUnreadable(err), nil
	}
	for _, ref := range refs {
		if reason := refOutOfScope(ref, senderFolders, targetFolders); reason != "" {
			return reason, nil
		}
		if reason := orgRefRefusal(p, ref, senderFolders); reason != "" {
			return reason, nil
		}
	}
	// Where an artifact's content came from goes with it, and so does the content.
	sources := []string{}
	if a := env.Metadata.Artifact; a != nil {
		sources = append(sources, a.Ref)
	}
	for _, v := range env.Metadata.Artifacts {
		sources = append(sources, v.SourceRef)
	}
	for _, ref := range sources {
		if ref == "" {
			continue
		}
		if reason := orgRefRefusal(p, ref, senderFolders); reason != "" {
			return reason, nil
		}
	}
	return "", nil
}

// orgUnreadable is why nothing goes out while the org's policy can't be trusted.
func orgUnreadable(err error) string {
	return err.Error() + "; nothing leaves a session until omni has a policy it can trust"
}

// messageLimit is budget.message_max_bytes, or its default. A budget that can't be
// read stops messages, as the guards on delivery do.
func (s *Server) messageLimit() (int64, error) {
	budget, err := s.budget("")
	if err != nil {
		return 0, err
	}
	switch limit := budget.MessageMaxBytes; {
	case limit == 0:
		return DefaultMessageBytes, nil
	case limit < 1 || limit > config.MessageBytesCeiling:
		return 0, errors.New("budget.message_max_bytes is invalid, so no message goes until it's fixed")
	default:
		return limit, nil
	}
}

// knownSecrets is what the daemon knows to be secret by value. With none configured
// it is the daemon's environment.
func (s *Server) knownSecrets() *tools.Secrets {
	if s.cfg.Secrets != nil {
		return s.cfg.Secrets()
	}
	return nil
}

// redactEnvelope takes the secrets out of everything a message says in words, and
// says what kinds it took out, in a stable order. With none found, out is env.
func redactEnvelope(env inbox.Envelope, known *tools.Secrets) (inbox.Envelope, []tools.SecretFound) {
	return redactEnvelopeBy(env, func(text string) (string, []tools.SecretFound) { return tools.RedactOutbound(text, known) })
}

// redactEnvelopeBy is redactEnvelope with what takes things out of each text.
func redactEnvelopeBy(env inbox.Envelope, take func(string) (string, []tools.SecretFound)) (inbox.Envelope, []tools.SecretFound) {
	out := env
	out.Parts = make([]inbox.Part, len(env.Parts))
	counts := map[string]int{}
	redact := func(text string) string {
		clean, found := take(text)
		for _, f := range found {
			counts[f.Kind] += f.Count
		}
		return clean
	}
	for i, p := range env.Parts {
		out.Parts[i] = inbox.Part{Text: redact(p.Text)}
	}
	out.Metadata.Topic = redact(env.Metadata.Topic)
	out.Metadata.Paths = slices.Clone(env.Metadata.Paths)
	for i := range out.Metadata.Paths {
		out.Metadata.Paths[i] = redact(out.Metadata.Paths[i])
	}
	if env.Metadata.Artifact != nil {
		r := *env.Metadata.Artifact
		r.Ref = redact(r.Ref)
		r.Provenance.Session, r.Provenance.Message, r.Provenance.Peer = redact(r.Provenance.Session), redact(r.Provenance.Message), redact(r.Provenance.Peer)
		out.Metadata.Artifact = &r
	}
	out.Metadata.Artifacts = slices.Clone(env.Metadata.Artifacts)
	for i := range out.Metadata.Artifacts {
		v := &out.Metadata.Artifacts[i]
		oldRef := v.Ref()
		v.Key, v.Content, v.Topic, v.SourceRef = redact(v.Key), redact(v.Content), redact(v.Topic), redact(v.SourceRef)
		if oldRef != v.Ref() {
			out.Metadata.Refs = slices.Clone(out.Metadata.Refs)
			for j := range out.Metadata.Refs {
				if out.Metadata.Refs[j] == oldRef {
					out.Metadata.Refs[j] = v.Ref()
				}
			}
		}
		v.Provenance.Session, v.Provenance.Message, v.Provenance.Peer = redact(v.Provenance.Session), redact(v.Provenance.Message), redact(v.Provenance.Peer)
		v.Refs = slices.Clone(v.Refs)
		for j := range v.Refs {
			v.Refs[j] = redact(v.Refs[j])
		}
		v.Hash = artifacts.Hash(v.Content)
	}
	if env.Metadata.Refs != nil {
		out.Metadata.Refs = slices.Clone(out.Metadata.Refs)
		for i, ref := range out.Metadata.Refs {
			out.Metadata.Refs[i] = redact(ref)
		}
	}
	if len(counts) == 0 {
		return env, nil
	}
	var found []tools.SecretFound
	for _, kind := range slices.Sorted(maps.Keys(counts)) {
		found = append(found, tools.SecretFound{Kind: kind, Count: counts[kind]})
	}
	return out, found
}

// refLine is the line or range a ref may end with, as in path:12 or path:12-20.
var refLine = regexp.MustCompile(`:\d+(?:[-:]\d+)?$`)

// refOutOfScope says why a ref can't go to the recipient, or "" if it can. Every ref
// is taken as a path, unless it is a URL: what a message points to is something the
// recipient goes on to read, so it has to be inside a folder both sessions may read,
// and nothing named like a credential, wherever it is. A path relative to nothing is
// relative to the sender's first folder. A path under a home directory written as ~
// can't be told apart from anyone's, so it goes nowhere.
func refOutOfScope(ref string, senderFolders, targetFolders []event.Folder) string {
	path := refLine.ReplaceAllString(ref, "")
	if rest, ok := strings.CutPrefix(path, "file://"); ok {
		path = rest
	} else if strings.Contains(path, "://") {
		return ""
	}
	quoted := fmt.Sprintf("%q", ref)
	switch {
	case path == "":
		return "ref " + quoted + " names no path"
	case strings.HasPrefix(path, "~"):
		return "ref " + quoted + " is under a home directory, outside what the recipient may read"
	case tools.SecretPath(path):
		return "ref " + quoted + " looks like it holds credentials, which no session passes to another"
	}
	readable := readableFolders(senderFolders)
	if !filepath.IsAbs(path) {
		if len(readable) == 0 {
			return "ref " + quoted + " is relative, and this session has no folder for it to be in"
		}
		path = filepath.Join(readable[0], path)
	}
	path = realPath(path)
	if path == "" {
		return "ref " + quoted + " goes through a link that leads nowhere, so where it ends up can't be known"
	}
	if tools.SecretPath(path) {
		return "ref " + quoted + " leads to something that looks like it holds credentials, which no session passes to another"
	}
	if !within(path, readable) {
		return "ref " + quoted + " is outside this session's folders"
	}
	if !within(path, readableFolders(targetFolders)) {
		return "ref " + quoted + " is outside what the recipient may read"
	}
	return ""
}

// readableFolders are the paths of the folders a session may read, as they really
// are on disk. A folder held only by name reaches nothing.
func readableFolders(folders []event.Folder) []string {
	var out []string
	for _, f := range folders {
		if f.Access != event.AccessRW && f.Access != event.AccessRO {
			continue
		}
		if real := realPath(f.Path); real != "" {
			out = append(out, real)
		}
	}
	return out
}

// within says whether path is one of roots or inside one.
func within(path string, roots []string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

// realPath is a clean absolute path with every link that exists along it followed, so
// that a link inside a folder can't point a recipient outside it. What doesn't exist
// yet is kept as written below the part that does. A link that leads nowhere gives "",
// as where it would lead can't be known.
func realPath(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		if _, err := os.Lstat(dir); err == nil {
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}
