package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/project"
)

const projectHelp = `omni project — settings for every session in a project: omni project config

USAGE
    omni project config get [KEY] [--all] [--json]
    omni project config set KEY VALUE [--yes]
    omni project config unset KEY [--yes]
    omni project config edit [--yes]
    omni project config import FILE [--yes]
    omni project config export [FILE]
    omni project config history [--json]

Every command takes --project NAME|ID, and otherwise works on the project of the
folder you're in.

Project settings are a layer of configuration you set once for a project, kept by
omni with the project's record, and applied to every session in it, native and
Claude Code or Codex, in all its folders. They use omni.conf's names:

    native.model, native.subagent_model, native.max_steps, native.max_depth, ...
    budget.session_max_dollars, budget.day_max_tokens, ...
    mode, [[route]], policy, read_only
    sandbox.network, sandbox.writable, sandbox.env.*
    [mcp.<server>], [models.<glob>]
    bridge, nudge, [schedule]

They beat omni.conf and the repo's ./.omni.conf, and lose to OMNI_* and the command
line. read_only, a denied tool and omni.conf turning the network off only ever
tighten: a project can add to them and never take away. Backends, the daemon's own
settings, audit export and retention stay in omni.conf.

VALUE is TOML, as written after "key = ". A bare word is a string, so
    omni project config set native.model claude-sonnet-5
    omni project config set budget.session_max_dollars 5
    omni project config set read_only '["vendor", "docs/generated"]'

A change that loosens what sessions may do (the bridge or the network on, a folder
more to write, a bigger cap or none, a more permissive policy) asks first, unless
--yes, and is logged: see "history".

"get" shows what the project sets, with what each comes to after every layer; with
KEY, that one value and what set it; with --all, every value a native session in the
project runs with, and its layer.

Changes apply when a session next starts. A running native session picks up a new
model and budget at its next turn. A running Claude Code or Codex session keeps its
launch flags until you relaunch it.

FLAGS
    --project P   the project, by name or ID
    --yes         confirm a change that loosens, without asking
    --all         every effective value, not only the project's
    --json        the daemon's answer, on one line
`

type projectFlags struct {
	project          string
	yes, all, asJSON bool
	helping          bool
	words            []string
}

func parseProjectFlags(raw []string) (projectFlags, error) {
	var f projectFlags
	for i := 0; i < len(raw); i++ {
		arg := raw[i]
		switch {
		case arg == "--project":
			if i+1 >= len(raw) {
				return f, errors.New("--project needs a project")
			}
			i++
			f.project = raw[i]
		case strings.HasPrefix(arg, "--project="):
			f.project = strings.TrimPrefix(arg, "--project=")
		case arg == "--yes" || arg == "-y":
			f.yes = true
		case arg == "--all":
			f.all = true
		case arg == "--json":
			f.asJSON = true
		case arg == "--help" || arg == "-h":
			f.helping = true
		case strings.HasPrefix(arg, "-") && arg != "-" && len(f.words) < 2:
			return f, fmt.Errorf("unknown flag %s", arg)
		default:
			f.words = append(f.words, arg)
		}
	}
	return f, nil
}

func runProject(inv *Invocation) int {
	f, err := parseProjectFlags(inv.SubcommandArgs)
	if err != nil {
		return usageErr(projectHelp, "%v", err)
	}
	if f.helping || len(f.words) == 0 {
		fmt.Fprint(os.Stdout, projectHelp)
		if len(f.words) == 0 && !f.helping {
			return exitUsage
		}
		return exitOK
	}
	if f.words[0] != "config" {
		return usageErr(projectHelp, "unknown project command %q (want: config)", f.words[0])
	}
	words := f.words[1:]
	if len(words) == 0 {
		return usageErr(projectHelp, "project config needs a command: get, set, unset, edit, import, export or history")
	}
	verb, args := words[0], words[1:]
	want := map[string][2]int{"get": {0, 1}, "set": {2, 2}, "unset": {1, 1}, "edit": {0, 0}, "import": {1, 1}, "export": {0, 1}, "history": {0, 0}}
	n, ok := want[verb]
	if !ok {
		return usageErr(projectHelp, "unknown project config command %q", verb)
	}
	if len(args) < n[0] || len(args) > n[1] {
		return usageErr(projectHelp, "project config %s takes %d to %d arguments", verb, n[0], n[1])
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	pc := projectConfig{d: d, out: os.Stdout, errOut: os.Stderr, in: &stdTerm{}, flags: f}
	if pc.ref, err = pc.resolve(ctx); err != nil {
		return report(err)
	}
	switch verb {
	case "get":
		return pc.get(ctx, args)
	case "set":
		return pc.write(ctx, "project.config.set", api.ProjectConfigSetParams{ProjectConfigRef: pc.ref, Key: args[0], Value: args[1]}, "set "+args[0])
	case "unset":
		return pc.write(ctx, "project.config.unset", api.ProjectConfigUnsetParams{ProjectConfigRef: pc.ref, Key: args[0]}, "unset "+args[0])
	case "edit":
		return pc.edit(ctx)
	case "import":
		return pc.importFile(ctx, args[0])
	case "export":
		return pc.export(ctx, args)
	default:
		return pc.history(ctx)
	}
}

type projectConfig struct {
	d      keyCaller
	out    io.Writer
	errOut io.Writer
	in     keyTerm
	flags  projectFlags
	ref    api.ProjectConfigRef
}

// resolve names the project: --project by ID, name or old name, or else the folder
// this runs in.
func (pc projectConfig) resolve(ctx context.Context) (api.ProjectConfigRef, error) {
	if pc.flags.project == "" {
		wd, err := os.Getwd()
		if err != nil {
			return api.ProjectConfigRef{}, err
		}
		return api.ProjectConfigRef{Path: wd}, nil
	}
	cursor := ""
	for {
		var page api.ListProjectsResult
		if err := pc.d.call(ctx, "project.list", api.ListProjectsParams{Cursor: cursor}, &page); err != nil {
			return api.ProjectConfigRef{}, err
		}
		for _, p := range page.Projects {
			if string(p.ID) == pc.flags.project || p.Name == pc.flags.project {
				return api.ProjectConfigRef{ProjectID: p.ID}, nil
			}
		}
		for _, p := range page.Projects {
			for _, alias := range p.Aliases {
				if alias == pc.flags.project {
					return api.ProjectConfigRef{ProjectID: p.ID}, nil
				}
			}
		}
		if page.NextCursor == "" {
			return api.ProjectConfigRef{}, &failure{code: exitUsage, msg: fmt.Sprintf("no project is called %s", pc.flags.project)}
		}
		cursor = page.NextCursor
	}
}

func (pc projectConfig) read(ctx context.Context) (api.ProjectConfigResult, error) {
	var res api.ProjectConfigResult
	err := pc.d.call(ctx, "project.config.get", pc.ref, &res)
	return res, err
}

func (pc projectConfig) get(ctx context.Context, args []string) int {
	res, err := pc.read(ctx)
	if err != nil {
		return report(err)
	}
	if pc.flags.asJSON {
		return pc.printJSON(res)
	}
	fmt.Fprintf(pc.out, "project %s (%s), settings revision %d\n\n", res.Project.Name, res.Project.ID, res.Rev)
	w := tabwriter.NewWriter(pc.out, 0, 2, 2, ' ', 0)
	switch {
	case len(args) == 1:
		key, found := args[0], false
		for _, e := range res.Entries {
			if e.Key == args[0] || strings.HasPrefix(e.Key, args[0]+".") || strings.HasPrefix(e.Key, args[0]+"[") {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", e.Key, e.Value, e.Layer, e.Source)
				found = true
			}
		}
		if !found {
			fmt.Fprintf(w, "%s\tnot set\n", key)
		}
	case pc.flags.all:
		for _, e := range res.Entries {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", e.Key, e.Value, e.Layer, e.Source)
		}
	default:
		if strings.TrimSpace(res.Settings) == "" {
			fmt.Fprintln(w, "this project has no settings of its own: every value comes from omni.conf and the layers around it")
		}
		for _, e := range res.Entries {
			if e.Layer == "project" {
				fmt.Fprintf(w, "%s\t%s\n", e.Key, e.Value)
			}
		}
	}
	w.Flush()
	for _, t := range res.Tightened {
		if len(args) == 0 || strings.HasPrefix(t.Key, args[0]) {
			fmt.Fprintf(pc.out, "\n%s: the project asks for %s, but %s keeps %s (this key only ever tightens)\n", t.Key, t.Wanted, t.By, t.Kept)
		}
	}
	fmt.Fprintf(pc.out, "\n%s\n", res.Note)
	return exitOK
}

// write sends a change, and asks before one that loosens anything, unless --yes.
func (pc projectConfig) write(ctx context.Context, method string, params any, what string) int {
	var res api.ProjectConfigWriteResult
	err := pc.d.call(ctx, method, params, &res)
	var refused *api.Error
	if errors.As(err, &refused) && refused.Data.Code == api.CodeConfirmationRequired {
		if !pc.confirm(refused.Data.Loosened) {
			fmt.Fprintln(pc.errOut, "omni: nothing was changed")
			return exitUsage
		}
		params = withConfirm(params)
		err = pc.d.call(ctx, method, params, &res)
	}
	if err != nil {
		return report(err)
	}
	if pc.flags.asJSON {
		return pc.printJSON(res)
	}
	fmt.Fprintf(pc.out, "%s in project %s (revision %d)\n", what, res.Project.Name, res.Project.SettingsRev)
	for _, l := range res.Loosened {
		fmt.Fprintf(pc.out, "  loosened, and logged: %s\n", l)
	}
	fmt.Fprintf(pc.out, "%s\n", res.Note)
	return exitOK
}

// confirm asks a person to agree to what a change loosens. Nothing but a terminal
// can say yes, apart from --yes.
func (pc projectConfig) confirm(loosened []config.Loosening) bool {
	fmt.Fprintln(pc.errOut, "this change loosens what sessions in the project may do:")
	for _, l := range loosened {
		fmt.Fprintf(pc.errOut, "  %s\n", l)
	}
	if pc.flags.yes {
		return true
	}
	if !pc.in.IsTerminal() {
		fmt.Fprintln(pc.errOut, "omni: stdin isn't a terminal to confirm at: run it again with --yes")
		return false
	}
	answer, err := pc.in.Line("go ahead? [y/N] ")
	return err == nil && (strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes"))
}

func withConfirm(params any) any {
	switch p := params.(type) {
	case api.ProjectConfigSetParams:
		p.Confirm = true
		return p
	case api.ProjectConfigUnsetParams:
		p.Confirm = true
		return p
	case api.ProjectConfigReplaceParams:
		p.Confirm = true
		return p
	}
	return params
}

func (pc projectConfig) edit(ctx context.Context) int {
	res, err := pc.read(ctx)
	if err != nil {
		return report(err)
	}
	dir, err := os.MkdirTemp("", "omni-project-")
	if err != nil {
		return report(err)
	}
	path := filepath.Join(dir, "settings.toml")
	header := fmt.Sprintf("# Settings for every session in project %s (%s).\n# omni project config --help lists the keys. Lines starting with # are kept.\n", res.Project.Name, res.Project.ID)
	text := res.Settings
	if strings.TrimSpace(text) == "" {
		text = header
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return report(err)
	}
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", editor+` "$1"`, "omni-editor", path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		errorf("the editor stopped: %v. Your edit is in %s: omni project config import %s", err, path, path)
		return exitSoftware
	}
	edited, err := os.ReadFile(path)
	if err != nil {
		return report(err)
	}
	if string(edited) == text {
		os.RemoveAll(dir)
		fmt.Fprintln(pc.out, "no change")
		return exitOK
	}
	rev := res.Rev
	code := pc.write(ctx, "project.config.replace", api.ProjectConfigReplaceParams{ProjectConfigRef: pc.ref, Settings: string(edited), IfRev: &rev}, "edited the settings")
	if code == exitOK {
		os.RemoveAll(dir)
	} else {
		errorf("your edit is kept in %s: mend it and run omni project config import %s", path, path)
	}
	return code
}

// maxImport bounds a settings file, as the daemon does.
const maxImport = 1 << 20

func (pc projectConfig) importFile(ctx context.Context, file string) int {
	var data []byte
	var err error
	if file == "-" {
		data, err = io.ReadAll(io.LimitReader(os.Stdin, maxImport+1))
	} else {
		var f *os.File
		if f, err = os.Open(file); err == nil {
			data, err = io.ReadAll(io.LimitReader(f, maxImport+1))
			f.Close()
		}
	}
	if err != nil {
		return report(err)
	}
	if len(data) > maxImport {
		errorf("%s is over %d bytes", file, maxImport)
		return exitUsage
	}
	return pc.write(ctx, "project.config.replace", api.ProjectConfigReplaceParams{ProjectConfigRef: pc.ref, Settings: string(data)}, "imported "+file)
}

func (pc projectConfig) export(ctx context.Context, args []string) int {
	res, err := pc.read(ctx)
	if err != nil {
		return report(err)
	}
	if len(args) == 0 || args[0] == "-" {
		fmt.Fprint(pc.out, res.Settings)
		return exitOK
	}
	if err := os.WriteFile(args[0], []byte(res.Settings), 0o600); err != nil {
		return report(err)
	}
	fmt.Fprintf(pc.out, "wrote %s\n", args[0])
	return exitOK
}

func (pc projectConfig) history(ctx context.Context) int {
	var res api.ProjectConfigHistoryResult
	if err := pc.d.call(ctx, "project.config.history", pc.ref, &res); err != nil {
		return report(err)
	}
	if pc.flags.asJSON {
		return pc.printJSON(res)
	}
	if len(res.Changes) == 0 {
		fmt.Fprintln(pc.out, "no changes logged")
		return exitOK
	}
	for _, c := range res.Changes {
		printChange(pc.out, c)
	}
	return exitOK
}

func printChange(out io.Writer, c project.Change) {
	fmt.Fprintf(out, "%s  revision %d  %s by %s\n", time.UnixMilli(c.AtMs).Format(time.DateTime), c.Rev, c.Method, c.By)
	for _, l := range c.Loosened {
		fmt.Fprintf(out, "    loosened (confirmed): %s\n", l)
	}
}

func (pc projectConfig) printJSON(v any) int {
	data, err := json.Marshal(v)
	if err != nil {
		return report(err)
	}
	fmt.Fprintln(pc.out, string(data))
	return exitOK
}

// projectLayerHere is the settings of the project the folder this runs in belongs
// to, for config to load as its project layer, or nil if it belongs to none. It never
// makes a project: only starting a session does that, and a new project has no
// settings. A store that can't be read gives none, with a warning, as the daemon's
// own plan for the session will say the same.
func projectLayerHere() *config.ProjectLayer {
	home, err := config.Home()
	if err != nil {
		return nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return nil
	}
	p, ok, err := project.NewStore(home).Resolve(wd)
	if err != nil {
		errorf("warning: project settings not read: %v", err)
		return nil
	}
	if !ok {
		return nil
	}
	return p.Layer()
}

// loadHere is config.Load with the project layer of the folder this runs in.
func loadHere(agent string) (*config.Effective, error) {
	return config.LoadWith(agent, agentDefaults(agent), config.LoadOptions{Project: projectLayerHere()})
}
