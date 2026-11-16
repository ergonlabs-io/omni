package policy

import (
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
)

// browserFloor is what a browser child (BR-10) is never allowed, whatever any layer
// says: it reads pages, so it must not hold a shell or a file edit. Spawning is
// refused too, or it could hand the work to a child that does. Each line is a layer
// of its own, so a deny here can't be answered by an allow anywhere.
var browserFloor = layers(mustParse(sourceOmni, `
tool bash  * deny
tool edit  * deny
tool spawn * deny
`))

// readOnlyMemory is what a role that can't be trusted to write notes is denied. A
// browser child reads pages. A wake is driven by a peer's message and is tainted from
// its first turn. Either could carry an injection into every later session through a
// note, so neither writes or forgets one, whatever any layer says.
var readOnlyMemory = layers(mustParse(sourceOmni, `
tool * memory:write:*         deny
tool * memory:forget:*        deny
tool * memory:forget-other:*  deny
`))

// roleFloor is the layers a role adds to a session's rules. A role this doesn't know
// adds nothing, so it can only be a plain session.
func roleFloor(role event.SessionRole) [][]Rule {
	switch role {
	case event.RoleBrowser:
		return append(slices.Clone(browserFloor), readOnlyMemory...)
	case event.RoleWake:
		return append([][]Rule{mustParse(sourceOmni, `
tool read * allow
tool search * allow
tool * * deny
`)}, readOnlyMemory...)
	case event.RoleSkillrun:
		// A skillrun session (TEACH-01) runs a recorded skill with no model, on pages from its
		// first step, so it gets what a browser child does: no shell, no edits, no children and
		// no notes.
		return append(slices.Clone(browserFloor), readOnlyMemory...)
	}
	return nil
}
