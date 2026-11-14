package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const memoryHelp = `omni memory — the notes a project's sessions keep for later sessions

USAGE
    omni memory list [--pending | --all] [--project <project>] [--json]
    omni memory show <id> [--project <project>] [--json]
    omni memory edit <id> | --new [--project <project>]
    omni memory forget <id> [--why <text>] [--project <project>]
    omni memory accept <id> [--project <project>]
    omni memory reject <id> [--project <project>]
    omni memory purge <id> [--yes] [--project <project>]

A project's notes are files under omni's home, shared by every session in the project,
wherever it works from. Sessions read and write them through omni.memory. A note a
session wrote while it held outside content (a web page, another session's words, a
file you attached) is pending: it is in no session's context until you accept it, and
it is archived if nobody does within 14 days. "list --pending" shows what tainted each
one and which session wrote it, and "show" shows the whole note. Read it before you
accept it: it is text from outside, and what you accept every later session believes.

"list" shows the notes in use, "--pending" what waits for you, and "--all" everything,
archived notes included. "edit" opens a note in $EDITOR; a note you change stays pending
if it was. "forget" archives a note, and editing it back in is how it is undone.
"purge" deletes one for good, and asks you to type its id first.

Accepting, rejecting, editing, forgetting and purging are yours, from a terminal of your
own: the daemon asks for a token only a client at one has. A process a session started
doesn't, so it can't change what sessions believe.

The default project is the one the current folder belongs to.

FLAGS
    --project <project>   a project's ID or name, instead of this folder's
    --pending             list only what waits for you
    --all                 list every note, whatever its state
    --why <text>          with forget, why
    --yes                 with purge, don't ask
    --new                 with edit, write a new note
    --json                the daemon's answer
`

type memoryFlags struct {
	project                   string
	pending, all, asJSON, yes bool
	isNew, helping            bool
	why                       string
	words                     []string
}

func parseMemoryFlags(raw []string) (memoryFlags, error) {
	var f memoryFlags
	value := func(i *int, flag string) (string, error) {
		*i++
		if *i == len(raw) {
			return "", fmt.Errorf("%s needs a value", flag)
		}
		return raw[*i], nil
	}
	for i := 0; i < len(raw); i++ {
		var err error
		switch arg := raw[i]; arg {
		case "--help", "-h":
			f.helping = true
		case "--pending":
			f.pending = true
		case "--all":
			f.all = true
		case "--json":
			f.asJSON = true
		case "--yes", "-y":
			f.yes = true
		case "--new":
			f.isNew = true
		case "--project":
			f.project, err = value(&i, arg)
		case "--why":
			f.why, err = value(&i, arg)
		default:
			if strings.HasPrefix(arg, "--") {
				return f, fmt.Errorf("unknown flag %q", arg)
			}
			f.words = append(f.words, arg)
		}
		if err != nil {
			return f, err
		}
	}
	return f, nil
}

func runMemory(inv *Invocation) int {
	flags, err := parseMemoryFlags(inv.SubcommandArgs)
	if err != nil {
		return memoryUsage(err.Error())
	}
	if flags.helping || len(flags.words) == 1 && flags.words[0] == "help" {
		fmt.Fprint(os.Stdout, memoryHelp)
		return exitOK
	}
	if len(flags.words) == 0 {
		return memoryUsage("memory needs an action")
	}
	wd, err := os.Getwd()
	if err != nil {
		return report(err)
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	m := memoryCommand{d: d, t: &stdTerm{}, out: os.Stdout, errOut: os.Stderr, wd: wd, flags: flags, edit: runEditor}
	return m.run(ctx)
}

func memoryUsage(why string) int {
	errorf("%s\n", why)
	fmt.Fprint(os.Stderr, memoryHelp)
	return exitUsage
}

// memoryCommand is omni memory, with its daemon, terminal and editor given.
type memoryCommand struct {
	d      keyCaller
	t      keyTerm
	out    io.Writer
	errOut io.Writer
	wd     string
	flags  memoryFlags
	// edit lets a person change text, as an editor does, and returns what they left.
	edit func(text string) (string, error)
}

func (m memoryCommand) run(ctx context.Context) int {
	action, args := m.flags.words[0], m.flags.words[1:]
	needID := func() (string, bool) {
		if len(args) != 1 {
			memoryUsage(fmt.Sprintf("memory %s takes one note id", action))
			return "", false
		}
		return args[0], true
	}
	switch action {
	case "list":
		if len(args) != 0 {
			return memoryUsage("memory list takes no arguments")
		}
		return m.list(ctx)
	case "show":
		if id, ok := needID(); ok {
			return m.show(ctx, id)
		}
	case "edit":
		if m.flags.isNew && len(args) == 0 {
			return m.editNote(ctx, "")
		}
		if id, ok := needID(); ok && !m.flags.isNew {
			return m.editNote(ctx, id)
		}
	case "forget":
		if id, ok := needID(); ok {
			return m.change(ctx, "memory.forget", func(ref api.MemoryRef, token string) any {
				return api.ForgetMemoryParams{MemoryRef: ref, ID: id, Why: m.flags.why, Token: token}
			}, id, "forgotten (archived)")
		}
	case "accept", "reject", "purge":
		if id, ok := needID(); ok {
			return m.decide(ctx, action, id)
		}
	default:
		return memoryUsage(fmt.Sprintf("no memory action %q", action))
	}
	return exitUsage
}

// ref names the project: --project by ID, name or old name, or else the folder this
// runs in.
func (m memoryCommand) ref(ctx context.Context) (api.MemoryRef, error) {
	if m.flags.project == "" {
		return api.MemoryRef{Path: m.wd}, nil
	}
	cursor := ""
	for {
		var page api.ListProjectsResult
		if err := m.d.call(ctx, "project.list", api.ListProjectsParams{Cursor: cursor}, &page); err != nil {
			return api.MemoryRef{}, err
		}
		for _, p := range page.Projects {
			if string(p.ID) == m.flags.project || p.Name == m.flags.project || containsString(p.Aliases, m.flags.project) {
				return api.MemoryRef{ProjectID: p.ID}, nil
			}
		}
		if page.NextCursor == "" {
			return api.MemoryRef{}, &failure{code: exitUsage, msg: fmt.Sprintf("no project is called %s", m.flags.project)}
		}
		cursor = page.NextCursor
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (m memoryCommand) list(ctx context.Context) int {
	ref, err := m.ref(ctx)
	if err != nil {
		return report(err)
	}
	params := api.ListMemoryParams{MemoryRef: ref}
	switch {
	case m.flags.pending:
		params.States = []string{"pending"}
	case !m.flags.all:
		params.States = []string{"active"}
	}
	if m.flags.asJSON {
		var raw map[string]any
		if err := m.d.call(ctx, "memory.list", params, &raw); err != nil {
			return report(err)
		}
		return printJSONTo(m.out, raw)
	}
	var got api.ListMemoryResult
	if err := m.d.call(ctx, "memory.list", params, &got); err != nil {
		return report(err)
	}
	w := tabwriter.NewWriter(m.out, 0, 2, 2, ' ', 0)
	for _, n := range got.Notes {
		fmt.Fprintln(w, noteRow(n))
	}
	w.Flush()
	if len(got.Notes) == 0 {
		switch {
		case m.flags.pending:
			fmt.Fprintln(m.errOut, "nothing is waiting for you")
		default:
			fmt.Fprintln(m.errOut, "no notes")
		}
	}
	// Files that aren't notes are said to a person, never to a session.
	for _, p := range got.Problems {
		fmt.Fprintf(m.errOut, "omni: not a note, and left out: %s\n", event.Excerpt(p, 200))
	}
	return exitOK
}

// noteRow is one note on a line. Every word of it was written by a session or a person
// and is cleaned, and the hook is quoted.
func noteRow(n api.MemoryNote) string {
	row := fmt.Sprintf("%s\t%s\t%s\t%s", clean(n.ID), n.State, event.Excerpt(n.Title, 40), strconv.Quote(event.Excerpt(n.Hook, 60)))
	if n.State == "pending" {
		row += "\t" + pendingWords(n)
	} else if n.AcceptedBy != "" {
		row += "\taccepted"
	}
	return row
}

// pendingWords says what a person needs to know about a note that waits: what tainted
// the session that wrote it, which session it was, and how long it has.
func pendingWords(n api.MemoryNote) string {
	words := "tainted by " + strings.Join(cleanAll(n.TaintKinds), ", ")
	if len(n.TaintKinds) == 0 {
		words = "written by " + n.Writer
	}
	if n.Session != "" {
		words += ", from session " + clean(n.Session)
	}
	if n.ExpiresAtMs != 0 {
		words += ", until " + time.UnixMilli(n.ExpiresAtMs).Format(time.DateOnly)
	}
	return "(" + words + ")"
}

func clean(s string) string { return event.Excerpt(s, 120) }

func cleanAll(list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = clean(s)
	}
	return out
}

func (m memoryCommand) show(ctx context.Context, id string) int {
	ref, err := m.ref(ctx)
	if err != nil {
		return report(err)
	}
	if m.flags.asJSON {
		var raw map[string]any
		if err := m.d.call(ctx, "memory.get", api.GetMemoryParams{MemoryRef: ref, ID: id}, &raw); err != nil {
			return report(err)
		}
		return printJSONTo(m.out, raw)
	}
	var got api.MemoryResult
	if err := m.d.call(ctx, "memory.get", api.GetMemoryParams{MemoryRef: ref, ID: id}, &got); err != nil {
		return report(err)
	}
	n := got.Note
	fmt.Fprintf(m.out, "%s (%s, %s)\n", event.Excerpt(n.Title, 120), clean(n.ID), n.State)
	if n.Hook != "" {
		fmt.Fprintf(m.out, "hook:    %s\n", event.Excerpt(n.Hook, 200))
	}
	fmt.Fprintf(m.out, "type:    %s\n", clean(n.Type))
	fmt.Fprintf(m.out, "written: %s by %s", time.UnixMilli(n.UpdatedAtMs).Format(time.DateTime), clean(n.Writer))
	if n.Session != "" {
		fmt.Fprintf(m.out, ", session %s", clean(n.Session))
	}
	fmt.Fprintln(m.out)
	if n.Tainted {
		fmt.Fprintf(m.out, "tainted: the session had read %s", strings.Join(cleanAll(n.TaintKinds), ", "))
		if n.AcceptedBy != "" {
			fmt.Fprintf(m.out, "; accepted by %s", clean(n.AcceptedBy))
		}
		fmt.Fprintln(m.out)
	}
	if n.State == "pending" {
		fmt.Fprintf(m.out, "waiting: archived on %s if nobody accepts it. omni memory accept %s, or reject\n",
			time.UnixMilli(n.ExpiresAtMs).Format(time.DateOnly), clean(n.ID))
	}
	// The body is text a session or another source wrote. A terminal acts on some
	// sequences rather than showing them, so it goes through the same cleaning as a log.
	fmt.Fprintf(m.out, "\n%s\n", event.Clean(n.Body))
	return exitOK
}

// person gets the token only a client at a terminal of its own can have. Why it can't
// is what a person is told: the daemon says so itself.
func (m memoryCommand) person(ctx context.Context) (string, error) {
	var auth api.AuthenticateResult
	if err := m.d.call(ctx, "approval.authenticate", api.Empty{}, &auth); err != nil {
		var refused *api.Error
		if errors.As(err, &refused) {
			return "", &failure{code: exitUnavailable, msg: "changing a project's memory is yours to do, from a terminal of your own: " + refused.Message}
		}
		return "", err
	}
	return auth.Token, nil
}

// change sends a person's change that takes a token, and says what it did.
func (m memoryCommand) change(ctx context.Context, method string, params func(ref api.MemoryRef, token string) any, id, did string) int {
	ref, err := m.ref(ctx)
	if err != nil {
		return report(err)
	}
	token, err := m.person(ctx)
	if err != nil {
		return report(err)
	}
	var got api.MemoryResult
	if err := m.d.call(ctx, method, params(ref, token), &got); err != nil {
		return report(err)
	}
	if m.flags.asJSON {
		return printJSONTo(m.out, got)
	}
	fmt.Fprintf(m.out, "%s: %s\n", clean(id), did)
	return exitOK
}

func (m memoryCommand) decide(ctx context.Context, action, id string) int {
	if action == "purge" && !m.flags.yes {
		if !m.t.IsTerminal() {
			fmt.Fprintf(m.errOut, "omni: purge deletes %s for good: run it at a terminal, or pass --yes\n", clean(id))
			return exitUsage
		}
		typed, err := m.t.Line(fmt.Sprintf("Delete note %s for good? Type its id to confirm: ", clean(id)))
		if err != nil || strings.TrimSpace(typed) != id {
			fmt.Fprintln(m.errOut, "omni: not purged")
			return exitUsage
		}
	}
	did := map[string]string{"accept": "accepted: sessions in the project will see it at their next turn", "reject": "rejected (archived)", "purge": "deleted"}[action]
	return m.change(ctx, "memory.decide", func(ref api.MemoryRef, token string) any {
		return api.DecideMemoryParams{MemoryRef: ref, ID: id, Action: action, Token: token}
	}, id, did)
}

// The text an editor is given, and what it takes back: a few keys, a line of dashes, and
// the body. Whatever comes back is read as a person's, and sent to the daemon, which
// cleans it.
const editorHint = "# Edit the note below the line of dashes, and the keys above it. Save and quit to keep it.\n"

func (m memoryCommand) editNote(ctx context.Context, id string) int {
	ref, err := m.ref(ctx)
	if err != nil {
		return report(err)
	}
	var cur api.MemoryNote
	if id != "" {
		var got api.MemoryResult
		if err := m.d.call(ctx, "memory.get", api.GetMemoryParams{MemoryRef: ref, ID: id}, &got); err != nil {
			return report(err)
		}
		cur = got.Note
	} else {
		cur.Type = "project"
	}
	text := editorHint + "title: " + strconv.Quote(event.Excerpt(cur.Title, 200)) + "\nhook: " + strconv.Quote(event.Excerpt(cur.Hook, 400)) + "\ntype: " + cur.Type + "\n---\n" + event.Clean(cur.Body) + "\n"
	edited, err := m.edit(text)
	if err != nil {
		return report(err)
	}
	title, hook, typ, body, err := parseEdited(edited)
	if err != nil {
		fmt.Fprintf(m.errOut, "omni: %v\n", err)
		return exitUsage
	}
	if edited == text {
		fmt.Fprintln(m.errOut, "nothing changed")
		return exitOK
	}
	token, err := m.person(ctx)
	if err != nil {
		return report(err)
	}
	var got api.MemoryResult
	err = m.d.call(ctx, "memory.update", api.UpdateMemoryParams{
		MemoryRef: ref, ID: id, Title: title, Hook: hook, Body: body, Type: typ, Version: cur.Version, Token: token,
	}, &got)
	if err != nil {
		return report(err)
	}
	fmt.Fprintf(m.out, "%s: kept (%s)\n", clean(got.Note.ID), got.Note.State)
	return exitOK
}

// parseEdited reads what the editor left. A line that starts with # above the dashes is
// a comment, and a value is a Go-quoted string or plain text.
func parseEdited(text string) (title, hook, typ, body string, err error) {
	head, rest, ok := strings.Cut(strings.ReplaceAll(text, "\r\n", "\n"), "\n---\n")
	if !ok {
		return "", "", "", "", errors.New("the line of dashes between the keys and the note is gone: nothing was kept")
	}
	body = strings.TrimSpace(rest)
	typ = "project"
	for line := range strings.Lines(head) {
		line = strings.TrimSpace(line)
		key, val, found := strings.Cut(line, ":")
		if line == "" || strings.HasPrefix(line, "#") || !found {
			continue
		}
		val = strings.TrimSpace(val)
		if unquoted, uerr := strconv.Unquote(val); uerr == nil {
			val = unquoted
		}
		switch strings.TrimSpace(key) {
		case "title":
			title = val
		case "hook":
			hook = val
		case "type":
			typ = val
		}
	}
	if strings.TrimSpace(title) == "" {
		return "", "", "", "", errors.New("a note needs a title: nothing was kept")
	}
	return title, hook, typ, body, nil
}

// runEditor is a person's editor on text, through a file only they can read.
func runEditor(text string) (string, error) {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	f, err := os.CreateTemp("", "omni-memory-"+rand.Text()[:6]+"-*.md")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o600); err != nil {
		return "", err
	}
	if _, err := f.WriteString(text); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	// The editor is a command line of the person's own, as git takes it.
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "omni-memory", f.Name())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("the editor %q failed: %w", editor, err)
	}
	data, err := os.ReadFile(f.Name())
	return string(data), err
}
