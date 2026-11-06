package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"github.com/ergonlabs-io/omni/internal/daemon"
)

// retentionTold is the file in the omni home that says a person has been told that
// omni deletes old sessions on its own (D77), so they are told once.
const retentionTold = "retention-told"

// tellRetentionOnTerminal is tellRetention for a person at a terminal. Output a
// program reads isn't where a person learns this, so it doesn't count as told.
func tellRetentionOnTerminal(home string) {
	if term.IsTerminal(int(os.Stderr.Fd())) {
		tellRetention(home, os.Stderr)
	}
}

// tellRetention says, the first time only, what omni deletes on its own and when.
// A home that isn't there yet, or an omni.conf that can't be read, waits for a
// later run: the first can't keep a record of having said it, and the second can't
// say what the setting is.
func tellRetention(home string, w io.Writer) {
	marker := filepath.Join(home, retentionTold)
	if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	if fi, err := os.Stat(home); err != nil || !fi.IsDir() {
		return
	}
	days, err := daemon.Models{Home: home}.RetentionDays()
	if err != nil {
		return
	}
	fmt.Fprintln(w, retentionNotice(days))
	_ = os.WriteFile(marker, nil, 0o600)
}

// retentionNotice is what a person is told about sessions.retention_days.
func retentionNotice(days int) string {
	if days < 1 {
		return "omni: sessions.retention_days is 0, so omni deletes no session on its own.\n" +
			"  Remove old ones with: omni sessions gc --older-than <days> --yes"
	}
	return fmt.Sprintf("omni: omni deletes a session on its own once nothing has touched it for %d days:\n"+
		"  its log, recordings, stored requests and checkpoints, with the sessions below it.\n"+
		"  A session that is running, followed or waiting for an answer stays.\n"+
		"  Change this with sessions.retention_days in omni.conf, where 0 turns it off.", days)
}
