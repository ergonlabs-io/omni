package policy

import "github.com/ergonlabs-io/omni/internal/event"

// browserFloor is what a browser child (BR-10) is never allowed, whatever any layer
// says: it reads pages, so it must not hold a shell or a file edit. Spawning is
// refused too, or it could hand the work to a child that does. Each line is a layer
// of its own, so a deny here can't be answered by an allow anywhere.
var browserFloor = layers(mustParse(sourceOmni, `
tool bash  * deny
tool edit  * deny
tool spawn * deny
`))

// roleFloor is the layers a role adds to a session's rules. A role this doesn't know
// adds nothing, so it can only be a plain session.
func roleFloor(role event.SessionRole) [][]Rule {
	if role == event.RoleBrowser {
		return browserFloor
	}
	return nil
}
