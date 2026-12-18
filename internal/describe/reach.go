package describe

import "fmt"

// fullFloor is what full access leaves of the floor. The locks in a folder, git
// hooks among them, go only in the folders the session can write: full opens the
// rest of the machine with none, so the person approving is told.
const fullFloor = "Protected paths such as SSH keys, omni's own data and your shell startup files stay closed. " +
	"Git hooks and folders such as .vscode and .claude are protected only in this session's folders, " +
	"so the command can change them in other projects."

// egressReach is what network is short of full: see sandbox.Egress.
const egressReach = "network for this command, through omni's egress proxy, with the same folders: the package registries " +
	"while the session isn't tainted, and github.com, which taints the session, and any other host only once a person opens it. "

// EscalationReach says what a level, network or full, opens on goos. It is what an approver reads,
// so it has to be what the sandbox does there. Linux binds / under full, which
// brings every Unix socket on the machine with it but the session bus, which the
// sandbox covers, since the keychain answers there. busOpen says the bus has an
// address no mount can cover. macOS keeps every socket shut. Full has no egress
// proxy, so it reaches what this computer does: its own services on loopback, the
// local network, and a cloud machine's metadata address. portsShut says omni's own
// ports, the model proxy's among them, are shut to it, which Seatbelt does (see
// ownports) as the command starts: a server or a background command that runs on
// can reach one omni starts later. On Linux nothing a command runs under can tell one
// port from another, so they stay open.
func EscalationReach(goos, esc string, busOpen, portsShut bool) string {
	const floor = "Protected paths stay closed."
	network := "network to anything this computer can reach, including services running on it " +
		"(such as omni's model proxy, databases and dev servers), your local network and cloud metadata addresses, "
	if portsShut {
		network = "network to anything this computer can reach, including services running on it " +
			"(such as databases and dev servers), your local network and cloud metadata addresses, " +
			"but not omni's own services that are running when it starts, such as its model proxy, "
	}
	switch {
	case esc == "network" && goos == "linux":
		return egressReach + "Unix sockets outside the session's folders stay closed. " + floor
	case esc == "network":
		return egressReach + "Unix sockets stay closed. " + floor
	case esc == "full" && goos == "linux" && busOpen:
		return network + "write access to the whole machine, and every Unix socket, " +
			"such as docker.sock, which can mean root, and the session bus, " +
			"which can read the keychain and MCP sign-ins. " + fullFloor
	case esc == "full" && goos == "linux":
		return network + "write access to the whole machine, and every Unix socket, " +
			"such as docker.sock, which can mean root. The session bus, where the keychain answers, " +
			"stays closed. " + fullFloor
	case esc == "full":
		return network + "and write access to the whole machine. Unix sockets stay closed. " + fullFloor
	}
	return ""
}

// fullBrief is a shorter EscalationReach for full access, for a dialog with no room
// for the whole of it. Each says the same dangers as the long one for the same goos and
// bus, with fewer examples, and leaves out only what stays closed: what is left out
// can only make full access sound more open than it is, never less. portsShut is
// such a limit, so it isn't said.
func fullBrief(goos string, busOpen bool) string {
	const opens = "the network, including this computer's own services, your local network and cloud metadata, " +
		"and writing anywhere but protected paths"
	switch {
	case goos == "linux" && busOpen:
		return opens + ", every Unix socket, which can mean root, and the keychain."
	case goos == "linux":
		return opens + ", and every Unix socket, which can mean root."
	}
	return opens + "."
}

// EscalationTitle is a request's title for an escalation: what the level opens.
func EscalationTitle(esc, reach string) string {
	return fmt.Sprintf("Run with %s access: %s", esc, reach)
}

// FullBrief is the short form of a full escalation's title, when the title is one omni
// builds for a sandbox of its own, and "" for any other: a title with no sandbox of
// omni's under it, or one omni didn't write, is only ever shown whole.
func FullBrief(title string) string {
	for _, goos := range []string{"darwin", "linux"} {
		for _, busOpen := range []bool{false, true} {
			for _, portsShut := range []bool{false, true} {
				if title == EscalationTitle("full", EscalationReach(goos, "full", busOpen, portsShut)) {
					return fullBrief(goos, busOpen)
				}
			}
		}
	}
	return ""
}
