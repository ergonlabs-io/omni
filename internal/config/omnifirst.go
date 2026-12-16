package config

import (
	"os"
	"path/filepath"
	"strings"
)

// OmniFirst returns the PATH value path with the folder of the omni binary omni at
// its front, so that a bare `omni` in a session's commands runs that binary: the
// daemon's own, of the same build as everything the session is told it can do.
// Without it a session runs whichever omni the login shell finds first, which can be
// an older build without the commands it is told about, or none at all on a Mac that
// has only the app.
//
// path is returned as it is when it already finds omni first, so nothing moves
// for a person whose PATH is right; when omni is empty, relative or not named
// omni; and when path is empty, as a PATH of one folder would lose the system's.
func OmniFirst(path, omni string) string {
	if path == "" || omni == "" || !filepath.IsAbs(omni) || filepath.Base(omni) != "omni" {
		return path
	}
	dir := filepath.Dir(omni)
	// A separator in the folder's name would split it, and its tail would be
	// looked up from wherever a command runs.
	if strings.ContainsRune(dir, os.PathListSeparator) {
		return path
	}
	if found, ok := lookIn(path, "omni"); ok && sameFile(found, omni) {
		return path
	}
	return dir + string(os.PathListSeparator) + path
}

// lookIn is the shell's search for name over a PATH value other than the process's
// own. ok is false when an empty or relative entry comes before the first match, as
// the shell then looks in a command's working folder, which isn't known here.
func lookIn(path, name string) (found string, ok bool) {
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			return "", false
		}
		file := filepath.Join(dir, name)
		if fi, err := os.Stat(file); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return file, true
		}
	}
	return "", true
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// SelfOmni is the running binary when it is an omni, by the path whose folder has
// it under that name: the real file's when a link such as Homebrew's leads there, so
// the folder put first holds omni and little else, or else the path it was started
// by. It is "" for a binary not named omni, such as a test's.
func SelfOmni() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil && filepath.Base(real) == "omni" {
		return real
	}
	if filepath.Base(exe) == "omni" {
		return exe
	}
	return ""
}
