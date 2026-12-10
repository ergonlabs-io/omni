//go:build !darwin && !linux

package docs

import (
	"errors"
	"os"
)

// The daemon writes a session's documents only where it can open a folder once
// and name every file in it: on macOS and Linux.

var errNoFolders = errors.New("this system can't write a session's documents safely")

type folder struct{ path string }

func openFolder(string) (*folder, error)                       { return nil, errNoFolders }
func makeFolder(string, func(string) error) error              { return errNoFolders }
func (d *folder) Close()                                       {}
func (d *folder) create(string, os.FileMode) (*os.File, error) { return nil, errNoFolders }
func (d *folder) open(string) (*os.File, error)                { return nil, errNoFolders }
func (d *folder) identity(string) (fileID, bool, error)        { return fileID{}, false, errNoFolders }
func (d *folder) remove(string) error                          { return errNoFolders }
func (d *folder) rename(string, string) error                  { return errNoFolders }
func (d *folder) names() ([]string, error)                     { return nil, errNoFolders }
func fileOf(*os.File) (fileID, os.FileInfo, error)             { return fileID{}, nil, errNoFolders }
func carryOwner(os.FileInfo, *os.File)                         {}
func carryXattrs(*os.File, *os.File)                           {}
func carryOrigin(string, *os.File) error                       { return nil }
