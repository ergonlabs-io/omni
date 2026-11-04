package nodebundle

import "strings"

// Kind keeps bundles in separate install directories and manifest namespaces.
type Kind string

const (
	BrowserDriver  Kind = "browser-driver"
	DocumentEngine Kind = "document-engine"
)

func (k Kind) label() string  { return strings.ReplaceAll(string(k), "-", " ") }
func (k Kind) header() string { return "omni " + k.label() + " 1" }
func (k Kind) short() string {
	if k == BrowserDriver {
		return "driver"
	}
	return "engine"
}
