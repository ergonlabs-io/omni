package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/profile"
)

// runAgent resolves and launches an agent.
//
// Phase 0 wiring is pending: config loading, proxy startup, and the PTY
// launcher land as those packages complete. What is implemented here is the
// validation that must happen BEFORE the child launches — failing after the
// agent has started is much worse than failing in 5ms
// (internal-docs/09-cli-design.md §9).
func runAgent(inv *Invocation) int {
	p := profile.Lookup(inv.Agent)
	if p == nil {
		errorf("agent %q not found\n", inv.Agent)
		if s := profile.Suggest(inv.Agent); len(s) > 0 {
			fmt.Fprintf(os.Stderr, "  did you mean: %s\n\n", strings.Join(s, ", "))
		}
		fmt.Fprintf(os.Stderr, "  known agents: %s\n", strings.Join(profile.Names(), ", "))
		fmt.Fprintf(os.Stderr, "  add your own: ~/.omni/profiles.d/<name>.conf\n")
		return exitUsage
	}

	// --all-traffic must fail loudly where Tier 2 is unsupported rather than
	// silently leaving traffic unintercepted (internal-docs/03).
	if inv.Has("--all-traffic") && !p.SupportsTier2() {
		errorf("agent %q does not support --all-traffic\n", p.Name)
		fmt.Fprintf(os.Stderr,
			"  no confirmed CA trust mechanism for this agent's runtime.\n"+
				"  its LLM traffic is still intercepted without --all-traffic.\n")
		return exitUsage
	}

	// --model-map requires a wire format we can decode.
	if len(inv.All("--model-map")) > 0 && !p.APIStyle.CanRewrite() {
		errorf("cannot apply --model-map for agent %q\n", p.Name)
		fmt.Fprintf(os.Stderr,
			"  model rewriting is Anthropic-only in this version.\n"+
				"  %s traffic passes through unchanged.\n", p.Name)
		return exitUsage
	}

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
	if inv.Has("--record-only") {
		overrides["mode"] = string(config.ModeRecord)
		overrides["record.enabled"] = "true"
	}
	if inv.Has("--no-record") {
		overrides["record.enabled"] = "false"
	}
	// --all-traffic sets nothing: Tier 2 full MITM is not implemented, so
	// there is no config key for it to move. The flag survives only for the
	// SupportsTier2 rejection above, which is a real check.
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
			errorf("%v\n", err)
			fmt.Fprintf(os.Stderr, "  install %s, or set `binary` under [agents.%s] in ~/.omni/omni.conf\n",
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

func runSubcommand(inv *Invocation) int {
	if len(inv.All("-c")) > 0 && inv.Subcommand != "config" && inv.Subcommand != "serve" {
		errorf("-c applies to `omni <agent>`, `omni serve` and `omni config`, not to %s\n", inv.Subcommand)
		fmt.Fprintf(os.Stderr, "  a running daemon keeps the settings it started with\n")
		return exitUsage
	}
	switch inv.Subcommand {
	case "help":
		fmt.Fprint(os.Stdout, helpText())
		return exitOK
	case "version":
		fmt.Fprintln(os.Stdout, versionString())
		return exitOK
	case "init":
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
	case "sessions":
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
		return runRoute(inv)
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
	case "escalations":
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
		errorf("not yet implemented: %s", inv.Subcommand)
		return exitSoftware
	default:
		errorf("unknown subcommand %q", inv.Subcommand)
		return exitUsage
	}
}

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

func runConfig(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) == 0 {
		errorf("config requires a subcommand: show, check, path")
		return exitUsage
	}

	// `--agent <name>` selects which agent's effective config to resolve.
	agent := ""
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--agent" {
			agent = args[i+1]
		}
	}

	settings, err := config.ParseOverrides(inv.All("-c"))
	if err != nil {
		errorf("%v", err)
		return exitUsage
	}

	switch args[0] {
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
		errorf("unknown config subcommand %q (want: show, check, path)", args[0])
		return exitUsage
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
