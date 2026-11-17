package event

// SharingEntry gives a named audience access to a project's or session's sessions.
// Audience names are resolved by the daemon, never by a repository.
type SharingEntry struct {
	Audience string `json:"audience" toml:"audience"`
	Level    string `json:"level" toml:"level"`
	// Key binds a peer: entry to the paired device it named when it was written: the
	// fingerprint of that device's pinned identity key. The daemon fills it in, and
	// an entry matches only the device holding that key, so a device paired again
	// under the same name doesn't take on what was shared with the one before.
	Key string `json:"key,omitempty" toml:"key,omitempty"`
}

// Sharing records a replacement session override or a client's attachment.
// An override with no entries hides the session. Inherit restores project sharing.
type Sharing struct {
	Action  string         `json:"action"`
	By      string         `json:"by"`
	Entries []SharingEntry `json:"entries,omitempty"`
	Inherit bool           `json:"inherit,omitempty"`
}

func (Sharing) ItemKind() Kind { return KindSharing }
func (s Sharing) text() string { return "sharing " + s.Action + " by " + s.By }
