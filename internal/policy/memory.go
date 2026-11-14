package policy

import (
	"fmt"
	"slices"
	"strings"
)

// MemoryServer is what a session calls omni's memory server, and the tools it asks of
// it are mcp:omni.memory/<action>. The name is under omni., which no file can take.
const MemoryServer = "omni.memory"

// toolPrefixMemory starts the name of something asked of the memory server.
const toolPrefixMemory = toolPrefixMCP + MemoryServer + "/"

// The actions a Query's Memory can name. Read, recall, write and forget are what a
// session's tools do. Forget-other is forgetting a note another session wrote. Accept,
// reject and purge are a person's, and aren't tools at all: they are asked of policy so
// that no rule can say a session may do them.
//
// Start is the server being started for a session, which is the first thing any call of
// it asks.
var memoryActions = []string{"start", "read", "recall", "write", "forget", "forget-other", "accept", "reject", "purge"}

// memoryScopes are the kinds of scope a note can be in. Later kinds are more of these.
var memoryScopes = []string{"project"}

// MemoryFact is the Memory of a Query for an action in a scope.
func MemoryFact(action, scope string) string { return action + ":" + scope }

// memoryTool is the tool a memory action is asked as. Forgetting another session's note
// is the same tool as forgetting your own: a rule on the tool covers both.
func memoryTool(action string) string {
	switch action {
	case "forget-other":
		action = "forget"
	case "start":
		return toolPrefixMemory + ":start"
	}
	return toolPrefixMemory + action
}

// validMemory reports whether a query's memory fact is one the daemon could have made:
// an action and a scope it knows, on the tool of that action. A call of the memory
// server with no fact is refused, as no rule written against actions could be trusted
// to have meant it.
func validMemory(q Query) bool {
	tool := q.Subject.Tool
	if q.Memory == "" {
		return !strings.HasPrefix(tool, toolPrefixMemory)
	}
	if q.Subject.Type != SubjectTool {
		return false
	}
	action, scope, ok := strings.Cut(q.Memory, ":")
	return ok && slices.Contains(memoryActions, action) && slices.Contains(memoryScopes, scope) && tool == memoryTool(action)
}

// checkMemoryPattern refuses a memory condition that could never match one, which in a
// deny rule would quietly stop nothing.
func checkMemoryPattern(pattern string) error {
	if pattern == "" {
		return nil
	}
	action, scope, ok := strings.Cut(pattern, ":")
	if !ok {
		scope = wildcard
	}
	if action != wildcard && !slices.Contains(memoryActions, action) {
		return fmt.Errorf("memory:%s: want an action (%s) and a scope (%s), as in memory:write:project", pattern, strings.Join(memoryActions, ", "), strings.Join(memoryScopes, ", "))
	}
	if scope != wildcard && !slices.Contains(memoryScopes, scope) {
		return fmt.Errorf("memory:%s: no scope %q, only %s", pattern, scope, strings.Join(memoryScopes, ", "))
	}
	return nil
}

// memoryFloor is what no layer lifts. Notes are a way for something that is said once
// to be believed by every later session, so what a session that has taken in outside
// content does to them waits for a person: a write is never an allow (the server holds
// it as pending, which is how the person is asked), and nor is forgetting what is
// there. Accepting and purging are a person's, each time. Each line is a layer of its
// own. A session that holds outside content can still read: the notes are its owner's.
var memoryFloor = layers(mustParse(sourceOmni, `
tool * tainted memory:write:*         ask
tool * tainted memory:forget:*        ask
tool * tainted memory:forget-other:*  ask
tool * memory:accept:*                person
tool * memory:purge:*                 person
`))
