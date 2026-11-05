package drift

import (
	"regexp"
	"strings"
)

// Normalization intentionally ignores runtime context, not user conversation:
//   - only system/instructions and system/developer messages are fingerprinted;
//   - cache_control is measured separately; runtime JSON keys below are dropped;
//   - bounded environment/git-status/file-list XML blocks keep just their tags;
//   - labeled runtime lines and git/file-list sections (through the next blank
//     line) are removed, including Claude's per-launch billing header;
//   - a "# MCP Server Instructions" section (to the next level-one heading) is
//     dropped, as it comes from the person's servers, not the agent's version;
//   - ISO dates/times, UUIDs and absolute POSIX/Windows paths become placeholders;
//   - whitespace and JSON object key order are canonicalized; tools are name sorted.
//
// Broad path/block removal favors avoiding warnings caused by private runtime
// context. It can hide a change confined to an ignored block or literal path.
// Unlabeled arbitrary prose is preserved: guessing which prose is a file list
// would hide real prompt changes. Sizes describe this normalized prefix.
var runtimeKeys = map[string]bool{
	"cache_control": true, "cwd": true, "working_directory": true,
	"current_date": true, "session_id": true, "sessionId": true,
	"git_status": true, "file_list": true, "files": true,
}
var runtimeBlocks = regexp.MustCompile(`(?is)<(environment_context|environment_details|git_status|file_list|available_files|session_id|cwd|current_date|working_directory)>.*?</(?:environment_context|environment_details|git_status|file_list|available_files|session_id|cwd|current_date|working_directory)>`)
var runtimeLine = regexp.MustCompile(`(?i)^\s*(?:[-*#]+\s*)?(?:(?:current |today.s )?(?:date|time)|working directory|current working directory|project (?:root|directory)|cwd|session[_ -]?id|x-anthropic-billing-header)\s*[:=].*$`)
var runtimeSection = regexp.MustCompile(`(?i)^\s*(?:[#]+\s*)?(?:git status|file list|files in (?:the )?(?:working directory|workspace))\s*:?.*$`)
var mcpSection = regexp.MustCompile(`(?im)^#\s*MCP Server Instructions\s*$`)
var levelOne = regexp.MustCompile(`(?m)^#\s`)
var dateText = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[T ][0-9:.]+(?:Z|[+-]\d{2}:?\d{2})?)?\b`)
var uuidText = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
var pathText = regexp.MustCompile(`(?:[A-Za-z]:\\|/)[A-Za-z0-9_~.][^\s<>"'\x60,;)}\]]*`)

func normalize(v any) any { return normalizeValue(v, true) }

func normalizeValue(v any, context bool) any {
	switch v := v.(type) {
	case string:
		v = runtimeBlocks.ReplaceAllString(v, "<$1><runtime></$1>")
		v = dropMCPSections(v)
		var lines []string
		section := false
		for _, line := range strings.Split(v, "\n") {
			if strings.TrimSpace(line) == "" {
				section = false
			}
			if runtimeSection.MatchString(line) {
				section = true
				continue
			}
			if section || runtimeLine.MatchString(line) {
				continue
			}
			lines = append(lines, line)
		}
		v = strings.Join(lines, "\n")
		v = dateText.ReplaceAllString(v, "<date>")
		v = uuidText.ReplaceAllString(v, "<id>")
		v = pathText.ReplaceAllString(v, "<path>")
		return strings.Join(strings.Fields(v), " ")
	case map[string]any:
		out := map[string]any{}
		for k, val := range v {
			if k != "cache_control" && !(context && runtimeKeys[k]) {
				out[k] = normalizeValue(val, context)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, val := range v {
			out[i] = normalizeValue(val, context)
		}
		return out
	default:
		return v
	}
}

// dropMCPSections removes each "# MCP Server Instructions" section, up to the next
// level-one heading or the end of the text.
func dropMCPSections(v string) string {
	for {
		loc := mcpSection.FindStringIndex(v)
		if loc == nil {
			return v
		}
		end := len(v)
		if next := levelOne.FindStringIndex(v[loc[1]:]); next != nil {
			end = loc[1] + next[0]
		}
		v = v[:loc[0]] + v[end:]
	}
}
