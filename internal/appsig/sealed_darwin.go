//go:build darwin

package appsig

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io/fs"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The code signing tool checks the bundle on disk as it is when it runs, and the
// kernel's code directory hash covers only the app's executable pages, not the
// JavaScript in app.asar or the Info.plist that vouches for it. So a program that can
// write the installed bundle could put its own app.asar and Info.plist in, have the
// app started, and put the real ones back before the bundle is checked. Nothing in
// the bundle, or in a folder above it, may be one the person can change: not theirs,
// which they could make writable, and not writable by them. Such a program runs as
// the person, so then it can't.
//
// A disk the person attached may show files as root's while the person can write
// the disk under them, so every folder has to be on a volume root owns that honours
// owners.
//
// The check is kept only for the bundle as it was when checked: every entry's file
// identity, owner, mode, size and times are in the key, and the change time among
// them can't be set back from outside the kernel. Every change time has to be from
// before the app started, too, so a bundle changed under a running app (by an
// install, say) isn't taken for what that app loaded.

// errChangeable is a bundle the person, or a program of theirs, could change.
var errChangeable = errors.New("the app can be changed by you, or by a program you run")

// sealed says whether nothing in bundle, nor any folder above it, can be changed by
// uid, and gives a fingerprint of all of it as it is now, and its latest change time.
func sealed(bundle string, uid int) (string, time.Time, error) {
	// A folder above reached through a link is checked where it really is, so the
	// bundle has to be named without one.
	if real, err := filepath.EvalSymlinks(bundle); err != nil || real != bundle {
		return "", time.Time{}, errors.New("the app is reached through a link")
	}
	return walk(bundle, func(path string, st *syscall.Stat_t) bool {
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFLNK:
			// A link can't be written, only replaced through its folder, which is checked.
			return false
		case syscall.S_IFDIR:
			var fs unix.Statfs_t
			if unix.Statfs(path, &fs) != nil || fs.Owner != 0 || fs.Flags&unix.MNT_IGNORE_OWNERSHIP != 0 {
				return true
			}
		}
		return int(st.Uid) == uid || unix.Access(path, unix.W_OK) == nil
	})
}

// walk fingerprints bundle and the folders above it, refusing any entry changeable
// says the person could change.
func walk(bundle string, changeable func(string, *syscall.Stat_t) bool) (string, time.Time, error) {
	h := sha256.New()
	var latest time.Time
	check := func(path string) error {
		var st syscall.Stat_t
		if err := syscall.Lstat(path, &st); err != nil {
			return err
		}
		if changeable(path, &st) {
			return errChangeable
		}
		var b [8 * 8]byte
		for i, v := range []uint64{uint64(st.Dev), st.Ino, uint64(st.Mode), uint64(st.Uid), uint64(st.Size),
			uint64(st.Mtimespec.Nano()), uint64(st.Ctimespec.Nano()), uint64(st.Flags)} {
			binary.LittleEndian.PutUint64(b[i*8:], v)
		}
		h.Write([]byte(path))
		h.Write([]byte{0})
		h.Write(b[:])
		if c := time.Unix(0, st.Ctimespec.Nano()); c.After(latest) {
			latest = c
		}
		return nil
	}
	for dir := filepath.Dir(bundle); ; dir = filepath.Dir(dir) {
		if err := check(dir); err != nil {
			return "", time.Time{}, err
		}
		if dir == "/" {
			break
		}
	}
	err := filepath.WalkDir(bundle, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return check(path)
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return hex.EncodeToString(h.Sum(nil)), latest, nil
}
