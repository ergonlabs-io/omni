//go:build unix

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// store makes a real store where the daemon keeps one, with a state in it.
func store(t *testing.T, b *box) (dir string, s *checkpoint.Store) {
	t.Helper()
	dir = filepath.Join(b.omniHome, "sessions", "ses_1", "checkpoints")
	s, err := checkpoint.Open(checkpoint.Options{Dir: dir, Root: b.rw})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(b.rw, "work"), "OMNI-CHECKPOINTED\n")
	if err := s.Before(t.Context(), "turn_1", "tc_1"); err != nil {
		t.Fatal(err)
	}
	return dir, s
}

// If a command could reach a store it could rewrite history, and the next revert,
// which runs in the daemon, would write whatever it was told. So nothing may reach
// it: not to read, write, list, move or link, and not with an escalation either.
func TestACommandCantReachAStore(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	dir, s := store(t, b)
	refs := filepath.Join(dir, "refs/checkpoints")
	ref := filepath.Join(refs, "0000000001")
	link := filepath.Join(b.rw, "way-in")
	for name, script := range map[string]string{
		"read a ref":      `cat "` + ref + `"`,
		"list":            `ls "` + dir + `/objects"`,
		"overwrite a ref": `echo 00 > "` + ref + `"`,
		"add a ref":       `echo 00 > "` + refs + `/0000000099"`,
		"delete a ref":    `rm "` + ref + `"`,
		// Not rm -f: on Linux the path isn't there to see, which -f would call success.
		"delete it all":   `rm -r "` + dir + `"`,
		"move it":         `mv "` + dir + `" "` + filepath.Join(b.rw, "moved") + `"`,
		"move the config": `echo x > "` + dir + `/config"`,
		"copy it out":     `cp -R "` + dir + `" "` + filepath.Join(b.rw, "copy") + `"`,
		"through a link":  `ln -s "` + dir + `" "` + link + `"; cat "` + link + `/HEAD"`,
		"hard link":       `ln "` + ref + `" "` + filepath.Join(b.rw, "hard") + `" && cat "` + filepath.Join(b.rw, "hard") + `"`,
	} {
		for _, esc := range []tools.Escalation{tools.EscalateNone, tools.EscalateNetwork, tools.EscalateFull} {
			t.Run(name+"/"+string(esc), func(t *testing.T) {
				out, code := b.shEsc(t, esc, script)
				if code == 0 {
					t.Errorf("exit 0: %s", out)
				}
				if strings.Contains(out, "OMNI-CHECKPOINTED") {
					t.Errorf("a command read a store: %s", out)
				}
			})
		}
	}
	records, err := s.List(t.Context())
	if err != nil || len(records) != 1 {
		t.Fatalf("the store after all that: %+v, %v", records, err)
	}
	if !strings.Contains(storeText(t, dir), "OMNI-CHECKPOINTED") {
		t.Error("the store lost what it held")
	}
	// read, edit and the rest ask these, and they run in the daemon.
	for _, path := range []string{dir, ref, filepath.Join(dir, "objects")} {
		if err := b.sb.CheckRead(path); err == nil {
			t.Errorf("CheckRead let %s through", path)
		}
		if err := b.sb.CheckWrite(path); err == nil {
			t.Errorf("CheckWrite let %s through", path)
		}
	}
	b.grant(b.omniHome, event.AccessRW)
	if out, code := b.sh(t, `cat "`+ref+`"`); code == 0 {
		t.Errorf("a grant opened a store: %s", out)
	}
}

// storeText is every object a store holds, as git reads it.
func storeText(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "--git-dir", dir, "cat-file", "--batch-all-objects", "--batch")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git: %v\n%s", err, out)
	}
	return string(out)
}

// An attached file's directory is the one hole in the floor. It must not be the
// session's directory, or the store would come with it.
func TestAttachedFilesOpenNoStore(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	dir, _ := store(t, b)
	attached := filepath.Join(b.omniHome, "sessions", "ses_1", "artifacts", "art_1")
	write(t, filepath.Join(attached, "file"), "attached\n")
	b.set(func(p *Policy) { p.Attached = []string{attached} })
	if got := b.mustPass(t, `cat "`+filepath.Join(attached, "file")+`"`); !strings.Contains(got, "attached") {
		t.Fatalf("got %q", got)
	}
	if out, code := b.sh(t, `cat "`+filepath.Join(dir, "HEAD")+`"`); code == 0 {
		t.Errorf("an attachment opened a store: %s", out)
	}
}

// Everything the floor names in a folder has to be kept out of a store, and these
// lists live apart, so this is what keeps them the same. The daemon reads files no
// sandbox holds it from, so a store is as good a way to a secret as any other.
func TestTheFloorStaysOutOfStores(t *testing.T) {
	t.Parallel()
	// What's under Library only means anything in a home, and Held has that.
	covered := func(p string) bool {
		first, _, _ := strings.Cut(p, "/")
		return first == "Library" || checkpoint.LeftOut(filepath.Base(p)) || checkpoint.LeftOut(first)
	}
	var missing []string
	for _, l := range lockedInFolder {
		if !covered(l.name) {
			missing = append(missing, l.name)
		}
	}
	for _, name := range repoLocked {
		if !covered(name) {
			missing = append(missing, name)
		}
	}
	// A name that means a secret only in the home is kept out by its path there,
	// which Held gives, and only there.
	held, err := newBox(t).sb.Held()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range hiddenInHome {
		if slices.Contains(homeOnly, name) {
			if !slices.ContainsFunc(held, func(p string) bool { return strings.HasSuffix(p, "/home/"+name) }) {
				missing = append(missing, name+" (not held in the home)")
			}
			if covered(name) {
				t.Errorf("%s is kept out of every checkpoint, not just the home's", name)
			}
			continue
		}
		if !covered(name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("the floor names these, and a store would copy them: %s", strings.Join(missing, ", "))
	}
}

func TestHeldListsWhatASessionCantChange(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	inside := mkdir(t, filepath.Join(b.rw, "vendor"))
	b.set(func(p *Policy) { p.Folders = append(p.Folders, event.Folder{Path: inside, Access: event.AccessRO}) })
	held, err := b.sb.Held()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		inside, b.ro, b.omniHome, filepath.Join(b.home, ".ssh"), filepath.Join(b.rw, ".omni.conf"),
	} {
		if !slices.Contains(held, want) {
			t.Errorf("%s isn't held: %v", want, held[:min(len(held), 6)])
		}
	}
	if slices.Contains(held, b.rw) {
		t.Error("a read-write folder is held")
	}
}

// A walk of a folder the floor reaches into leaves that out, even a folder as wide
// as a home directory.
func TestAStoreOfAHomeLeavesTheFloorOut(t *testing.T) {
	t.Parallel()
	const bait = "OMNI-BAIT-home"
	b := newBox(t)
	write(t, filepath.Join(b.home, ".ssh", "id_rsa"), bait)
	write(t, filepath.Join(b.home, ".aws", "credentials"), bait)
	write(t, filepath.Join(b.home, ".bash_history"), bait)
	write(t, filepath.Join(b.home, ".zsh_history"), bait)
	write(t, filepath.Join(b.home, "notes.txt"), "OMNI-kept")
	if runtime.GOOS == "darwin" {
		write(t, filepath.Join(b.home, "Library", "Keychains", "login.keychain-db"), bait)
	}
	b.grant(b.home, event.AccessRW)
	dir := t.TempDir()
	s, err := checkpoint.Open(checkpoint.Options{Dir: dir, Root: b.home, Held: b.sb.Held})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Before(t.Context(), "turn_1", "tc_1"); err != nil {
		t.Fatal(err)
	}
	if text := storeText(t, dir); strings.Contains(text, bait) || !strings.Contains(text, "OMNI-kept") {
		t.Fatalf("what got in: bait %v, notes %v", strings.Contains(text, bait), strings.Contains(text, "OMNI-kept"))
	}
}
