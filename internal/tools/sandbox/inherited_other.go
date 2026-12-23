//go:build !unix

package sandbox

// KeepInheritedDescriptors has nothing to do here. Neither sandbox runs on such a
// system.
func KeepInheritedDescriptors() {}
