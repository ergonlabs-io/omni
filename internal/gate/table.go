package gate

import (
	"encoding/json"
	"strings"
)

// Agents the gate knows the tools of. Any other gets the strict default for every tool.
const (
	Claude = "claude"
	Codex  = "codex"
)

// kind is what a tool can do, as far as the gate is concerned.
type kind int

const (
	// gated is the strict default: a tool that runs something, changes something or
	// reaches past the machine. A tainted session's call waits for a person.
	gated kind = iota
	// safe reads what is already on the machine or keeps the agent's own notes, so
	// it can't carry anything out of the session.
	safe
	// spawn starts a child. Hooks fire inside children on both agents (SP-08), so a
	// child's calls come back through this gate with the parent's session, and the
	// spawn itself needs nothing more, apart from the inputs claudeSpawnRefused names.
	spawn
	// off is a vendor browser or computer-use tool. It is never allowed while the
	// bridge is on, tainted or not, and whatever a person would say (BR-21). Without
	// the bridge it is a gated tool that taints.
	off
	// ownBrowser is omni's own browser in this launch (BR-33), whose server holds its
	// own controls: see Decide.
	ownBrowser
)

// tool is the table's answer for one name.
type tool struct {
	kind kind
	// taints says the call brings in content omni can't vouch for: what it returns
	// marks the session before the agent sees it.
	taints bool
	// source is how a taint from this tool is logged.
	source string
}

// claudeTools are Claude Code's own tools by the name its hook sends. A name that
// isn't here, and doesn't start mcp__, is gated. Deliberate choices, for D26:
//
//   - Agent (and Task, its old name) and Workflow start children, whose calls the
//     gate sees. Remote isolation and teammates don't run under it: see
//     claudeSpawnRefused.
//   - Skill loads instructions a person installed, and does nothing by itself.
//   - SendMessage can reach other local sessions, outside this gate, so it is gated.
//   - CronCreate and ScheduleWakeup leave a prompt to run later, so they are gated.
//     Listing and deleting are safe.
var claudeTools = map[string]tool{
	"Read":            {kind: safe},
	"Glob":            {kind: safe},
	"Grep":            {kind: safe},
	"LS":              {kind: safe},
	"NotebookRead":    {kind: safe},
	"LSP":             {kind: safe},
	"TodoWrite":       {kind: safe},
	"TodoRead":        {kind: safe},
	"TaskCreate":      {kind: safe},
	"TaskGet":         {kind: safe},
	"TaskList":        {kind: safe},
	"TaskUpdate":      {kind: safe},
	"TaskOutput":      {kind: safe},
	"BashOutput":      {kind: safe},
	"TaskStop":        {kind: safe},
	"KillShell":       {kind: safe},
	"KillBash":        {kind: safe},
	"AskUserQuestion": {kind: safe},
	"EnterPlanMode":   {kind: safe},
	"ExitPlanMode":    {kind: safe},
	"ToolSearch":      {kind: safe},
	"Skill":           {kind: safe},
	"CronList":        {kind: safe},
	"CronDelete":      {kind: safe},
	"Agent":           {kind: spawn},
	"Task":            {kind: spawn},
	"Workflow":        {kind: spawn},

	"Bash":           {kind: gated},
	"Write":          {kind: gated},
	"Edit":           {kind: gated},
	"MultiEdit":      {kind: gated},
	"NotebookEdit":   {kind: gated},
	"SendMessage":    {kind: gated},
	"CronCreate":     {kind: gated},
	"ScheduleWakeup": {kind: gated},
	"WebFetch":       {kind: gated, taints: true, source: "web"},
	"WebSearch":      {kind: gated, taints: true, source: "web"},
	// Claude's own way to an MCP server's resources. What a server says taints (D60).
	"ListMcpResourcesTool": {kind: gated, taints: true, source: "mcp"},
	"ReadMcpResourceTool":  {kind: gated, taints: true, source: "mcp"},
}

// codexTools are Codex's tools by the name its hook sends, which isn't always the
// tool's own: exec_command arrives as Bash (SP-03). Deliberate choices, for D26:
//
//   - read_mcp_resource and the resource listings have no mcp__ prefix, so a named
//     matcher missed them. They are something asked of a server, so they are gated,
//     and what they return taints.
//   - write_stdin ran no hook on 0.163.0. A Codex that does run one for it gets it
//     gated like Bash.
//   - The collaboration tools start, wait on and message children, whose calls come
//     back here. Their names change with the model (SP-08), so they go by suffix.
var codexTools = map[string]tool{
	"update_plan":                 {kind: safe},
	"view_image":                  {kind: safe},
	"Bash":                        {kind: gated},
	"apply_patch":                 {kind: gated},
	"Write":                       {kind: gated},
	"Edit":                        {kind: gated},
	"write_stdin":                 {kind: gated},
	"exec_command":                {kind: gated},
	"shell":                       {kind: gated},
	"local_shell":                 {kind: gated},
	"shell_command":               {kind: gated},
	"web_search":                  {kind: gated, taints: true, source: "web"},
	"web_fetch":                   {kind: gated, taints: true, source: "web"},
	"Agent":                       {kind: spawn},
	"spawn_agent":                 {kind: spawn},
	"read_mcp_resource":           {kind: gated, taints: true, source: "mcp"},
	"list_mcp_resources":          {kind: gated, taints: true, source: "mcp"},
	"list_mcp_resource_templates": {kind: gated, taints: true, source: "mcp"},
}

// codexCollaboration are the endings of the names Codex gives the tools that work
// with children: collaborationspawn_agent on V2 models, multi_agent_v1wait_agent on
// V1. Only a name with no __ in it can match one, so no MCP tool can.
var codexCollaboration = []string{
	"spawn_agent", "wait_agent", "followup_task", "send_message", "send_input",
	"resume_agent", "close_agent", "list_agents",
}

// classify looks a tool up. own is the MCP server that is omni's bridge, whose
// answers are omni's own words and messages that carry their sender's taint, and
// browser is omni's browser. Both are checked before a name can look like a vendor
// browser's. Codex spells own with each - as _, and only Codex's calls are matched
// that way: Claude Code keeps the name as it is.
func classify(agent, name, own, browser string) tool {
	if server, ok := mcpServer(name); ok {
		if own != "" && (server == own || agent == Codex && sameServer(server, own)) {
			return tool{kind: gated}
		}
		if browser != "" && sameServer(server, browser) {
			return tool{kind: ownBrowser}
		}
		if drivesScreen(name) {
			return tool{kind: off, taints: true, source: "browser:" + server}
		}
		return tool{kind: gated, taints: true, source: "mcp:" + server}
	}
	if drivesScreen(name) {
		return tool{kind: off, taints: true, source: "browser"}
	}
	var table map[string]tool
	switch agent {
	case Claude:
		table = claudeTools
	case Codex:
		table = codexTools
	}
	if t, ok := table[name]; ok {
		return t
	}
	if agent == Codex && !strings.Contains(name, "__") {
		for _, suffix := range codexCollaboration {
			if strings.HasSuffix(name, suffix) {
				return tool{kind: spawn}
			}
		}
	}
	return tool{kind: gated}
}

// sameServer says a hook's server name is this launch's server called name. Codex
// sends a server's name with each - as _ (seen on 0.163.0), and Claude Code as it is.
// The random part of the name is what a repository can't know, so treating the two
// spellings as one gives nothing away.
func sameServer(sent, name string) bool {
	return sent == name || sent == strings.ReplaceAll(name, "-", "_")
}

// mcpServer is the server an mcp__<server>__<tool> name points at. A server name can
// hold __, and so can a tool's, so this is only as good as the name: it decides what
// a taint is logged as, never whether a call is gated.
func mcpServer(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return "", false
	}
	server, _, _ := strings.Cut(rest, "__")
	return server, true
}

// claudeSpawnRefused says why a tainted session can't start this child, or "". A
// remote child runs in the cloud and a teammate in a process of its own, and neither
// was seen to run this gate (SP-08). Input that can't be read is treated as asking
// for both.
func claudeSpawnRefused(input json.RawMessage) string {
	var in struct {
		Isolation any `json:"isolation"`
		TeamName  any `json:"team_name"`
	}
	if len(input) > 0 && json.Unmarshal(input, &in) != nil {
		return "omni couldn't read what this child would be started with"
	}
	if s, ok := in.Isolation.(string); ok && s == "remote" {
		return "a remote child runs outside omni's gate"
	} else if in.Isolation != nil && !ok {
		return "omni couldn't read what this child would be started with"
	}
	if in.TeamName != nil && in.TeamName != "" {
		return "a teammate runs outside omni's gate"
	}
	return ""
}

// screenWords are what a vendor's browser and computer-use tools are called by, once
// case and separators are dropped: Claude in Chrome (mcp__claude-in-chrome__*) and
// computer use (mcp__computer-use__*) arrive as MCP servers, and Codex's browser and
// computer-use plugins by names of the same kind. They are network tools that read
// pages and screens, which are untrusted content, and that act in the person's own
// signed-in apps, so they are off in a session with the bridge on (BR-21, D53). A name
// that only looks like one is off too: that is the stricter side of a guess.
var screenWords = []string{"browser", "chrome", "computeruse", "computer", "playwright", "puppeteer"}

// drivesScreen says a tool's name is a browser or computer-use tool's.
func drivesScreen(name string) bool {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r != '-' && r != '_' && r != '.' && r != ' ' {
			b.WriteRune(r)
		}
	}
	n := b.String()
	for _, w := range screenWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}
