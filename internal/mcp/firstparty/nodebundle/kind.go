package nodebundle

import "strings"

// Kind keeps bundles in separate install directories and manifest namespaces.
type Kind string

const (
	BrowserDriver  Kind = "browser-driver"
	DocumentEngine Kind = "document-engine"
	// NodeRuntime is Node alone, which the other two run on: pinned once, installed
	// once, and staged with whichever bundle is launched.
	NodeRuntime Kind = "node-runtime"
)

func (k Kind) label() string  { return strings.ReplaceAll(string(k), "-", " ") }
func (k Kind) header() string { return "omni " + k.label() + " 1" }
func (k Kind) short() string {
	switch k {
	case BrowserDriver:
		return "driver"
	case NodeRuntime:
		return "runtime"
	}
	return "engine"
}

// setup is the command that installs the bundle.
func (k Kind) setup() string {
	switch k {
	case BrowserDriver:
		return "omni setup browser"
	case NodeRuntime:
		return "omni setup documents (or browser)"
	}
	return "omni setup documents"
}
