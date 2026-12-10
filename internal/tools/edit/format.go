package edit

import (
	"strings"

	"github.com/ergonlabs-io/omni/internal/modelname"
)

// Format is how a model writes an edit.
type Format string

const (
	FormatStrReplace Format = "str_replace"
	FormatApplyPatch Format = "apply_patch"
	FormatHashline   Format = "hashline"
)

// familyFormats maps model families to formats, and is the only place that
// does. Anything not listed gets hash anchors, which need no training on a
// format. Entries match exactly or as a prefix of a model name, because a
// provider's family names its wire protocol: a Grok model behind an
// OpenAI-style endpoint should be looked up by its model name.
var familyFormats = []struct {
	prefix string
	format Format
}{
	{"anthropic", FormatStrReplace},
	{"claude", FormatStrReplace},
	{"openai", FormatApplyPatch},
	{"gpt", FormatApplyPatch},
	{"codex", FormatApplyPatch},
	{"chatgpt", FormatApplyPatch},
	// Both often view a file with bash or search and not read, then make up anchors.
	{"qwen", FormatStrReplace},
	{"deepseek", FormatStrReplace},
}

// FormatFor picks the format for a model family or model name.
func FormatFor(family string) Format {
	f := modelname.Parse(family).Base
	for _, e := range familyFormats {
		if strings.HasPrefix(f, e.prefix) {
			return e.format
		}
	}
	return FormatHashline
}

// PatchGrammar is the apply_patch format as a Lark grammar, for a provider
// that can constrain a freeform tool's output to one. Run takes that output as
// well as the JSON form, through the same parser.
const PatchGrammar = `start: "*** Begin Patch" LF file+ "*** End Patch" LF?
file: add | delete | update
add: "*** Add File: " PATH LF ("+" TEXT? LF)*
delete: "*** Delete File: " PATH LF
update: "*** Update File: " PATH LF ("*** Move to: " PATH LF)? hunk*
hunk: ("@@" (" " TEXT)? LF)* ((" " | "-" | "+") TEXT? LF)+ ("*** End of File" LF)?
PATH: /[^\r\n]+/
TEXT: /[^\r\n]*/
LF: /\r?\n/
`

// The descriptions are part of a frozen prefix with a small budget, so each
// says only what a model gets wrong without it.
var formats = map[Format]struct{ description, schema string }{
	FormatStrReplace: {
		description: "Replace text in a file. old_str must match exactly, including whitespace, and be unique unless replace_all is set. " +
			"An empty old_str creates a new file with new_str. Read a file before editing it. " +
			"If a call's outcome is unclear, send it again: a repeat reports already_applied.",
		schema: `{"type":"object","properties":{` +
			`"path":{"type":"string"},` +
			`"old_str":{"type":"string"},` +
			`"new_str":{"type":"string"},` +
			`"replace_all":{"type":"boolean"}},` +
			`"required":["path","old_str","new_str"]}`,
	},
	FormatApplyPatch: {
		description: "Edit files with a patch:\n" +
			"*** Begin Patch\n*** Update File: a.go\n@@ func main() {\n context\n-old\n+new\n*** End Patch\n" +
			"Also *** Add File: path (every line +), *** Delete File: path, and *** Move to: path after Update File. " +
			"@@ takes a line from the file, never line numbers. Lines with only + go right after the @@ line; " +
			"use *** End of File to append. Context must be unique. Read a file before editing it. " +
			"If a call's outcome is unclear, send it again: a repeat reports already_applied.",
		schema: `{"type":"object","properties":{"patch":{"type":"string"}},"required":["patch"]}`,
	},
	FormatHashline: {
		description: "read shows each line as LINE:HASH|text. " +
			"Each edit has text and one of: start (replace through end, or just that line; empty text deletes), " +
			"after, before (insert; after \"0\" is the top of the file). Each of these is one anchor: a line's LINE:HASH, such as 12:vqk. " +
			"Anchors refer to the file before this call. Use create for a new file. " +
			"If a call's outcome is unclear, send it again: a repeat reports already_applied.",
		schema: `{"type":"object","properties":{` +
			`"path":{"type":"string"},` +
			`"edits":{"type":"array","items":{"type":"object","properties":{` +
			`"start":{"type":"string"},"end":{"type":"string"},"after":{"type":"string"},"before":{"type":"string"},"text":{"type":"string"}},` +
			`"required":["text"]}},` +
			`"create":{"type":"string"}},` +
			`"required":["path"]}`,
	},
}
