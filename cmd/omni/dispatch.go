package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/profile"
)

// runAgent resolves and launches an agent.
//
// The validation here must happen BEFORE the child launches: failing after the
// agent has started is much worse than failing in 5ms.
func runAgent(inv *Invocation) int {
	p := profile.Lookup(inv.Agent)
	if p == nil {
		errorf("agent %q not found", inv.Agent)
		if s := profile.Suggest(inv.Agent); len(s) > 0 {
			hint("did you mean: %s\n", strings.Join(s, ", "))
		}
		hint("known agents: %s", strings.Join(profile.Names(), ", "))
		return exitUsage
	}

	// --model-map requires a wire format we can decode.
	if len(inv.All("--model-map")) > 0 && !p.APIStyle.CanRewrite() {
		errorf("cannot apply --model-map for agent %q", p.Name)
		fmt.Fprintf(os.Stderr,
			"  model rewriting is Anthropic-only in this version.\n"+
				"  %s traffic passes through unchanged.\n", p.Name)
		return exitUsage
	}

	// Asked before the config is loaded, which makes the home to keep the project in.
	fresh := noHomeYet()

	eff, err := loadHere(p.Name)
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}

	settings, err := config.ParseOverrides(inv.All("-c"))
	if err != nil {
		errorf("%v", err)
		return exitUsage
	}
	for key := range settings {
		// It would do nothing here, and look as though it had.
		if config.NativeKey(key) && !config.BudgetKey(key) {
			errorf("%s applies to native sessions, not to %s: give it to `omni serve`", key, p.Name)
			return exitUsage
		}
	}

	// Apply CLI flags as the highest precedence layer.
	overrides := map[string]string{}
	if v, ok := inv.Get("--mode"); ok {
		overrides["mode"] = v
	}
	// Recording is off by default (see config.Effective.RecordEnabled), so
	// --record is the flag that turns it on for one run. --no-record is its
	// counterpart for a config that has switched it on persistently, and
	// wins when both are given: the flag that writes less to disk should be
	// the one that survives an ambiguous command line.
	if inv.Has("--record") {
		overrides["record.enabled"] = "true"
	}
	if inv.Has("--no-record") {
		overrides["record.enabled"] = "false"
	}
	if len(overrides) > 0 {
		if err := eff.Override(overrides, "command line"); err != nil {
			errorf("%v", err)
			return exitUsage
		}
	}
	if err := applySettings(eff, settings); err != nil {
		errorf("%v", err)
		return exitUsage
	}
	binPath := eff.Binary.V
	if binPath == "" {
		if binPath, err = p.Resolve(); err != nil {
			errorf("%v", err)
			hint("install %s, or set `binary` under [agents.%s] in ~/.omni/omni.conf",
				p.Binary, p.Name)
			return exitUnavailable
		}
	}

	// Before the checks, so they judge the upstream this launch will use.
	routing := planCodexRouting(p, eff)

	// Config problems must surface before the child launches.
	if issues := eff.Check(); len(issues) > 0 {
		for _, is := range issues {
			fmt.Fprintf(os.Stderr, "omni: %s: %s (%s)\n", is.Path, is.Message, is.Source)
		}
		if eff.HasErrors() {
			return exitConfig
		}
	}

	// --model-map is layer 6 for routing: each flag becomes a rule ahead of
	// the file-configured ones, so a one-off rewrite wins over config
	// without the user having to edit anything.
	if err := applyModelMapFlags(eff, inv.All("--model-map")); err != nil {
		errorf("%v", err)
		return exitUsage
	}

	if inv.Has("--dry-run") {
		return dryRun(inv, p, eff, binPath, routing)
	}
	if fresh {
		firstRun()
	}
	return launch(inv, p, eff, binPath, routing, nil)
}

// applySettings applies -c, the highest layer. A bad value is an error here, as the
// person typing it is who needs to hear, and not something to report and carry on from.
func applySettings(eff *config.Effective, settings map[string]string) error {
	if err := eff.Override(settings, config.OverrideSource); err != nil {
		return err
	}
	for _, is := range eff.Check() {
		if is.Source == config.OverrideSource && is.Level >= config.LevelError {
			return fmt.Errorf("-c %s: %s", is.Path, is.Message)
		}
	}
	return nil
}

// subcommandFlags are the global flags that mean something before a subcommand. -c
// has its own check. The rest are for launching an agent, and ignoring one would run
// the command as though it hadn't been asked: --dry-run init would still write.
var subcommandFlags = []string{"-c", "--verbose", "-v"}

func runSubcommand(inv *Invocation) int {
	for _, f := range inv.Flags {
		if !slices.Contains(subcommandFlags, f.Name) {
			errorf("%s applies to `omni <agent>`, not to %s", f.Name, inv.Subcommand)
			hint("a command's own flags go after it: omni %s --help", inv.Subcommand)
			return exitUsage
		}
	}
	if len(inv.All("-c")) > 0 && inv.Subcommand != "config" && inv.Subcommand != "serve" {
		errorf("-c applies to `omni <agent>`, `omni serve` and `omni config`, not to %s", inv.Subcommand)
		hint("a running daemon keeps the settings it started with")
		return exitUsage
	}
	if _, ok := experimentalCommands[inv.Subcommand]; ok && !experimentalOn() {
		return refuseExperimental(inv.Subcommand)
	}
	if now, ok := deprecatedCommands[inv.Subcommand]; ok {
		errorf("warning: omni %s is now omni %s, and the old name will be removed", inv.Subcommand, now)
	}
	switch inv.Subcommand {
	case "help":
		return runHelp(inv)
	case "version":
		fmt.Fprintln(os.Stdout, versionString())
		return exitOK
	case "init":
		switch args := inv.SubcommandArgs; {
		case len(args) == 1 && (args[0] == "--help" || args[0] == "-h"):
			fmt.Fprint(os.Stdout, initHelp)
			return exitOK
		case len(args) > 0:
			errorf("init takes no arguments, and got %q", args[0])
			return exitUsage
		}
		code := runInit()
		if code == exitOK {
			// install.sh ends here, so this is where an upgrade takes effect.
			if home, err := config.Home(); err == nil {
				settleDaemon(context.Background(), home)
			}
			autostartDaemon(inv)
		}
		return code
	case "config":
		return runConfig(inv)
	case "daemon":
		return runDaemon(inv)
	case "serve":
		return runServe(inv)
	case "report":
		return runReport(inv)
	case "session", "sessions":
		return runSessions(inv)
	case "status":
		return runStatus(inv)
	case "agents":
		return runAgents(inv)
	case "models":
		return runModels(inv)
	case "gateway":
		return runGateway(inv)
	case "project":
		return runProject(inv)
	case "key":
		return runKey(inv)
	case "attach":
		return runAttach(inv)
	case "revert":
		return runRevert(inv)
	case "eval":
		return runEval(inv)
	case "route":
		errorf("omni route is now omni eval route")
		return exitUsage
	case "todo":
		return runTodo(inv)
	case "chat":
		return runChat(inv)
	case "bridge":
		return runBridge(inv.SubcommandArgs)
	case "gate":
		return runGate(inv.SubcommandArgs)
	case "idle-hook":
		return runIdleHook(inv.SubcommandArgs)
	case "mcp":
		return runMCP(inv)
	case "approve":
		return runApprove(inv)
	case "unlock":
		return runUnlock(inv)
	case "stop":
		return runStop(inv)
	case "doc":
		return runDoc(inv)
	case "ocr":
		return runOCR(inv)
	case "skill":
		return runSkill(inv)
	case "setup":
		return runSetup(inv)
	case "breaker":
		return runBreaker(inv)
	case "activity":
		return runActivity(inv)
	case "browser":
		return runBrowser(inv)
	case "acp":
		return runACP(inv)
	case "ask":
		return runAsk(inv)
	case "schedule":
		return runSchedule(inv)
	case "memory":
		return runMemory(inv)
	case "escalation", "escalations":
		return runEscalations(inv)
	case "inbox":
		return runInbox(inv)
	case "tasks":
		return runTasks(inv)
	case "device":
		return runDevice(inv)
	case "whoami":
		return runWhoami(inv)
	case "peers":
		return runPeers(inv)
	case "ca", "completions":
		// Names kept for later, so that no agent can take them.
		errorf("%s isn't part of omni yet", inv.Subcommand)
		return exitUsage
	default:
		errorf("unknown subcommand %q", inv.Subcommand)
		return exitUsage
	}
}

const initHelp = `omni init — create or repair ~/.omni

USAGE
    omni init

Makes omni's home (~/.omni, or $OMNI_HOME) with omni.conf, an empty credentials
file and sessions/, and starts the daemon. It never overwrites or removes what is
there. omni <agent> does this itself on a machine that has no home yet.
`

func runInit() int {
	home, err := config.Home()
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	created, err := config.Init(home)
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	if len(created) == 0 {
		fmt.Fprintf(os.Stdout, "%s already initialized; nothing to do\n", home)
	}
	for _, path := range created {
		fmt.Fprintf(os.Stdout, "created %s\n", path)
	}
	tellRetention(home, os.Stdout)
	// Init does not tighten a directory that already existed, so say so
	// rather than leave a loose home looking like a successful bootstrap.
	warnPermissions(home)
	return exitOK
}

// warnPermissions prints any permission problems in the omni home. Warnings
// only: they never change the exit code, and never stop a launch.
func warnPermissions(home string) {
	for _, w := range config.PermissionWarnings(home) {
		fmt.Fprintf(os.Stderr, "omni: warning: %s\n", w)
	}
}

const configHelp = `omni config — show, check, and locate configuration

USAGE
    omni config path
    omni config show  [--agent <name>] [-c <key=value>]... [--json]
    omni config check [--agent <name>] [-c <key=value>]...

FLAGS
    --agent <name>   the effective config of this agent (claude, codex, native)
    -c <key=value>   override one key, as it would for a run; repeatable
    --json           show only: {"schema_version":1,"agent":...,"settings":[...]},
                     each setting a key, its value, where it came from and
                     whether it is experimental
`

// configArgs is what `omni config` was asked.
type configArgs struct {
	verb, agent string
	json, help  bool
	settings    []string
}

// parseConfigArgs takes what it understands and refuses everything else: a flag
// that was ignored would look as though it had worked. settings are those given
// before the subcommand.
func parseConfigArgs(args, settings []string) (configArgs, error) {
	c := configArgs{settings: settings}
	for i := 0; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		take := func() (string, error) {
			if !inline {
				if i+1 >= len(args) {
					return "", fmt.Errorf("%s requires a value", name)
				}
				i++
				value = args[i]
			}
			if value == "" {
				return "", fmt.Errorf("%s requires a value", name)
			}
			return value, nil
		}
		var err error
		switch {
		case name == "--agent":
			c.agent, err = take()
		case name == "-c":
			var v string
			v, err = take()
			c.settings = append(c.settings, v)
		case args[i] == "--json":
			c.json = true
		case args[i] == "--help" || args[i] == "-h":
			c.help = true
		case strings.HasPrefix(args[i], "-") || c.verb != "":
			return c, fmt.Errorf("unknown config argument %q", args[i])
		default:
			c.verb = args[i]
		}
		if err != nil {
			return c, err
		}
	}
	if c.help {
		return c, nil
	}
	switch c.verb {
	case "show", "check":
	case "path":
		if c.agent != "" || len(c.settings) > 0 {
			return c, errors.New("config path takes no flags")
		}
	case "":
		return c, errors.New("config requires a subcommand: show, check, path")
	default:
		return c, fmt.Errorf("unknown config subcommand %q (want: show, check, path)", c.verb)
	}
	if c.json && c.verb != "show" {
		return c, fmt.Errorf("--json applies to config show, not config %s", c.verb)
	}
	if c.agent != "" && c.agent != daemon.NativeAgent && profile.Lookup(c.agent) == nil {
		return c, fmt.Errorf("agent %q not found; known agents: %s, %s", c.agent, strings.Join(profile.Names(), ", "), daemon.NativeAgent)
	}
	return c, nil
}

// configDocument is what omni config show --json prints.
type configDocument struct {
	SchemaVersion int             `json:"schema_version"`
	Agent         string          `json:"agent"`
	Settings      []configSetting `json:"settings"`
	Tightened     []string        `json:"tightened,omitempty"`
}

type configSetting struct {
	Key          string `json:"key"`
	Value        string `json:"value"`
	Source       string `json:"source"`
	Experimental bool   `json:"experimental,omitempty"`
}

func runConfig(inv *Invocation) int {
	c, err := parseConfigArgs(inv.SubcommandArgs, inv.All("-c"))
	if err != nil {
		errorf("%v", err)
		return exitUsage
	}
	if c.help {
		fmt.Fprint(os.Stdout, configHelp)
		return exitOK
	}
	agent := c.agent

	settings, err := config.ParseOverrides(c.settings)
	if err != nil {
		errorf("%v", err)
		return exitUsage
	}

	switch c.verb {
	case "path":
		home, err := config.Home()
		if err != nil {
			errorf("%v", err)
			return exitConfig
		}
		fmt.Fprintln(os.Stdout, home)
		return exitOK

	case "show":
		eff, err := loadHere(agent)
		if err != nil {
			errorf("%v", err)
			return exitConfig
		}
		if err := applySettings(eff, settings); err != nil {
			errorf("%v", err)
			return exitUsage
		}
		if c.json {
			doc := configDocument{SchemaVersion: 1, Agent: agent, Settings: []configSetting{}}
			for _, r := range eff.Rows() {
				doc.Settings = append(doc.Settings, configSetting{r.Path, r.Value, r.Source, r.Experimental})
			}
			for _, t := range eff.Tightened {
				doc.Tightened = append(doc.Tightened, fmt.Sprint(t))
			}
			return printJSON(doc)
		}
		fmt.Fprint(os.Stdout, eff.Show())
		return exitOK

	case "check":
		eff, err := loadHere(agent)
		if err != nil {
			errorf("%v", err)
			return exitConfig
		}
		if err := applySettings(eff, settings); err != nil {
			errorf("%v", err)
			return exitUsage
		}
		var homes []string
		if home, herr := config.Home(); herr == nil {
			warnPermissions(home)
			homes = append(homes, home)
		}
		issues := append(eff.Check(), eff.ModelNotes()...)
		badPolicy := policyIssues(homes)
		issues = append(issues, badPolicy...)
		if len(issues) == 0 {
			fmt.Fprintln(os.Stdout, "config ok")
			return exitOK
		}
		for _, is := range issues {
			fmt.Fprintf(os.Stderr, "omni: %s: %s (%s)\n", is.Path, is.Message, is.Source)
		}
		if eff.HasErrors() || len(badPolicy) > 0 {
			return exitConfig
		}
		return exitOK

	default:
		return exitSoftware // parseConfigArgs lets no other verb through
	}
}

// policyIssues reads the policy a session started here would run under, the way
// the daemon does, so a bad rule shows up now and not as a run that won't start. This
// is here because config can't import policy.
func policyIssues(homes []string) []config.Issue {
	var out []config.Issue
	bad := func(source string, err error) {
		if err != nil {
			out = append(out, config.Issue{Path: "policy", Message: err.Error(), Source: source, Level: config.LevelError})
		}
	}
	// The org's policy is read by Load, which reports whether it can be trusted: see
	// config.Effective.OrgPolicy. Its rules are parsed here, as the daemon will.
	if home := firstOf(homes); home != "" {
		if p := org.Load(org.System(home)).Policy; p != nil {
			_, err := policy.ParseList(p.Path+" rules", p.Rules)
			bad(p.Path, err)
		}
	}
	var files []string
	for _, home := range homes {
		files = append(files, config.UserPolicyPath(home))
	}
	for _, path := range files {
		_, err := policy.Load(path)
		bad(path, err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return out
	}
	path := config.ProjectConfigPath(cwd)
	rules, err := config.LoadProjectPolicy(cwd)
	if err == nil {
		_, err = policy.ParseList(path+" policy", rules)
	}
	bad(path, err)
	return out
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func agentDefaults(agent string) config.AgentDefaults {
	if p := profile.Lookup(agent); p != nil {
		return config.AgentDefaults{APIStyle: string(p.APIStyle), Upstream: p.Upstream}
	}
	return config.AgentDefaults{}
}
