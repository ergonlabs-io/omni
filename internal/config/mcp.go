package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// maxToolTimeout is the longest tool_timeout, which is also the most any server's own
// file can ask for.
const maxToolTimeout = time.Hour

// MCPName is what an MCP server or tool may be called. Names reach the model as part
// of the session's own context, so they can't be allowed to say anything. It is also
// what keeps enabled_tools and disabled_tools to exact names: it has no room for a
// pattern.
var MCPName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// ScriptPrefix starts the names of omni's own servers as a script names them (_browser,
// _doc), so no configured server's name can start with it.
const ScriptPrefix = "_"

// MCPRule is one [mcp.<id>] table, with provenance per key. A key the table doesn't
// set has an empty Source.
type MCPRule struct {
	Enabled       Value[bool]
	EnabledTools  Value[[]string]
	DisabledTools Value[[]string]
	ToolTimeout   Value[time.Duration]
	// unreadable says disabled_tools held something that isn't a tool's name. What it
	// was meant to stop can't be told, so the server is off until that's fixed.
	unreadable bool
}

// MCPLimit is what config says about one server in a native session. The zero value
// says nothing. Nothing here can add a server or make one usable: internal/mcp only
// applies this to servers that are already on a session's list.
type MCPLimit struct {
	// Off takes the server off the list.
	Off bool
	// EnabledTools, if it isn't nil, is the only tools the server can offer. An empty
	// one is none at all. DisabledTools are taken away after that. Both are exact names.
	EnabledTools  []string
	DisabledTools []string
	// ToolTimeout is how long one request gets. Zero leaves that alone.
	ToolTimeout time.Duration
}

// MCPLimits resolves [mcp], by server name.
func (e *Effective) MCPLimits() map[string]MCPLimit {
	out := make(map[string]MCPLimit, len(e.MCP))
	for id, r := range e.MCP {
		out[id] = MCPLimit{
			Off:           r.unreadable || (r.Enabled.Source != "" && !r.Enabled.V),
			EnabledTools:  slices.Clone(r.EnabledTools.V),
			DisabledTools: slices.Clone(r.DisabledTools.V),
			ToolTimeout:   r.ToolTimeout.V,
		}
	}
	return out
}

// applyMCP overlays [mcp] tables onto e, a key at a time. A list replaces a lower
// layer's. A table is about a server by name and doesn't say one exists, so naming one
// nobody has does nothing.
func applyMCP(e *Effective, tables map[string]rawMCP, loc locator, issues *[]Issue) {
	refuse := func(path, source, message string, level Level) {
		*issues = append(*issues, Issue{Path: path, Message: message, Source: source, Level: level})
	}
	const shaped = "looks like a credential (API key or bearer token), and never goes in config"
	for _, id := range slices.Sorted(maps.Keys(tables)) {
		r := tables[id]
		base := "mcp." + id + "."
		switch {
		case looksLikeCredential(id):
			// The Path can't name the table: here the name is what mustn't be repeated.
			refuse("mcp", loc("mcp."+id), shaped, LevelFatal)
			continue
		case !MCPName.MatchString(id):
			refuse("mcp."+id, loc("mcp."+id), "this can't be a server's name, so it would never apply", LevelError)
			continue
		case strings.HasPrefix(id, ScriptPrefix):
			refuse("mcp."+id, loc("mcp."+id), "names starting "+ScriptPrefix+" are kept for omni's own servers, so no configured server has one and this would never apply", LevelError)
			continue
		}
		rule := e.MCP[id]
		if r.Enabled != nil {
			rule.Enabled = Value[bool]{*r.Enabled, loc(base + "enabled")}
		}
		if r.EnabledTools != nil {
			path := base + "enabled_tools"
			// What's left out is only a tool the server doesn't get to offer.
			kept, _ := toolNames(r.EnabledTools, path, loc, issues)
			rule.EnabledTools = Value[[]string]{kept, loc(path)}
		}
		if r.DisabledTools != nil {
			path := base + "disabled_tools"
			kept, ok := toolNames(r.DisabledTools, path, loc, issues)
			rule.DisabledTools = Value[[]string]{kept, loc(path)}
			rule.unreadable = !ok
		}
		if r.ToolTimeout != nil {
			path := base + "tool_timeout"
			if looksLikeCredential(*r.ToolTimeout) {
				refuse(path, loc(path), shaped, LevelFatal)
			} else if d, ok := durationOK(r.ToolTimeout, path, loc, issues); ok {
				if d > maxToolTimeout {
					refuse(path, loc(path), fmt.Sprintf("%s is over the limit of %s", d, maxToolTimeout), LevelError)
				} else {
					rule.ToolTimeout = Value[time.Duration]{d, loc(path)}
				}
			}
		}
		e.MCP[id] = rule
	}
}

// toolNames keeps what can be a tool's name, and reports the rest. A list is never
// nil, as an empty one is a setting. ok says everything was kept.
func toolNames(names []string, path string, loc locator, issues *[]Issue) (kept []string, ok bool) {
	kept, ok = []string{}, true
	for _, name := range names {
		switch {
		case looksLikeCredential(name):
			*issues = append(*issues, Issue{Path: path, Message: "looks like a credential (API key or bearer token), and never goes in config", Source: loc(path), Level: LevelFatal})
		case !MCPName.MatchString(name):
			*issues = append(*issues, Issue{
				Path:    path,
				Message: fmt.Sprintf("%q is not a tool's name: these are exact names, not patterns. If this is disabled_tools, the server is off until it's fixed", name),
				Source:  loc(path),
				Level:   LevelError,
			})
		default:
			kept = append(kept, name)
			continue
		}
		ok = false
	}
	return kept, ok
}
