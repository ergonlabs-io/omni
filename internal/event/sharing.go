package event

// SharingEntry gives a named audience access to a project's or session's sessions.
// Audience names are resolved by the daemon, never by a repository.
type SharingEntry struct {
	Audience string `json:"audience" toml:"audience"`
	Level    string `json:"level" toml:"level"`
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
