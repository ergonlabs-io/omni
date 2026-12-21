package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func bash(t *testing.T, cmd string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDeletesReadsWhatACommandRemoves(t *testing.T) {
	dir, home := "/Users/p/Documents", "/Users/p"
	cases := []struct {
		cmd    string
		paths  []string
		unsure bool
	}{
		{"ls -la", nil, false},
		{"rm notes.txt", []string{"/Users/p/Documents/notes.txt"}, false},
		{"rm -rf ~/Desktop/old", []string{"/Users/p/Desktop/old"}, false},
		{"cd Work && rm -f a.txt", []string{"/Users/p/Documents/Work/a.txt"}, false},
		{"rm -- -odd", []string{"/Users/p/Documents/-odd"}, false},
		{"unlink /tmp/x", []string{"/tmp/x"}, false},
		{`rm "$TMPDIR/scratch.txt"`, nil, false},
		{"cd $TMPDIR && rm -rf work", nil, false},
		{"rm $FILE", nil, true},
		{`cd "$X" && rm a`, nil, true},
		{"find . -name '*.log' -delete", []string{"/Users/p/Documents"}, false},
		{`find Old -exec rm {} \;`, []string{"/Users/p/Documents/Old"}, false},
		{"find . -name x", nil, false},
		{"ls | xargs rm", nil, true},
		{"sudo rm a", []string{"/Users/p/Documents/a"}, false},
		{"timeout 5 rm a", []string{"/Users/p/Documents/a"}, false},
		{"env A=1 rm a", []string{"/Users/p/Documents/a"}, false},
		{"sh -c 'rm a'", []string{"/Users/p/Documents/a"}, false},
		// A cd that fails leaves the next command where it was, unless it is behind
		// the cd's &&.
		{`bash -lc "cd Work; rm b"`, []string{"/Users/p/Documents/Work/b", "/Users/p/Documents/b"}, false},
		{`bash -lc "cd Work && rm b"`, []string{"/Users/p/Documents/Work/b"}, false},
		{"git clean -fdx", nil, true},
		{"git reset --hard", nil, true},
		{"git status", nil, false},
		{"git rm --cached a", nil, false},
		{"rsync -a --delete src/ dst/", nil, true},
		{"mv a.txt $TMPDIR/", []string{"/Users/p/Documents/a.txt"}, false},
		{"mv a.txt $DEST", nil, true},
		{"rm ~other/x", nil, true},
		{"cd ~ && trash Desktop/a", []string{"/Users/p/Desktop/a"}, false},
	}
	for _, c := range cases {
		d := Deletes("bash", bash(t, c.cmd), dir, home)
		if !slices.Equal(d.Paths, c.paths) || (len(d.Unsure) > 0) != c.unsure || d.Trash != strings.Contains(c.cmd, "trash") {
			t.Errorf("%s: %+v", c.cmd, d)
		}
	}
}

func TestDeletesReadsAMove(t *testing.T) {
	d := Deletes("bash", bash(t, "mv a.txt b.txt Sorted/"), "/w", "/h")
	if len(d.Paths) != 0 || len(d.Moves) != 2 || d.Moves[0] != (Move{From: "/w/a.txt", Word: "a.txt", To: "/w/Sorted"}) || len(d.Replaced) != 0 {
		t.Errorf("%+v", d)
	}
	d = Deletes("bash", bash(t, "mv new.txt old.txt"), "/w", "/h")
	if !slices.Equal(d.Replaced, []string{"/w/old.txt"}) || len(d.Moves) != 1 {
		t.Errorf("%+v", d)
	}
	d = Deletes("bash", bash(t, "mv -t /w/Sorted a b"), "/w", "/h")
	if len(d.Moves) != 2 || d.Moves[1].To != "/w/Sorted" {
		t.Errorf("%+v", d)
	}
}

func TestDeletesExpandsAPattern(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.log", "b.log", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := Deletes("bash", bash(t, "rm *.log"), dir, "/h")
	if !slices.Equal(d.Paths, []string{filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log")}) {
		t.Errorf("%+v", d)
	}
}

func TestDeletesReadsTheTrashAndEditTools(t *testing.T) {
	d := Deletes(TrashToolName, json.RawMessage(`{"paths":["a.txt","/x/b"]}`), "/w", "/h")
	if !d.Trash || !slices.Equal(d.Paths, []string{"/w/a.txt", "/x/b"}) {
		t.Errorf("%+v", d)
	}
	patch := "*** Begin Patch\n*** Delete File: old.txt\n*** Add File: new.txt\n+hi\n*** End Patch"
	in, _ := json.Marshal(map[string]string{"patch": patch, "workdir": "Sub"})
	d = Deletes("edit", in, "/w", "/h")
	if !d.Trash || !slices.Equal(d.Paths, []string{"/w/Sub/old.txt"}) {
		t.Errorf("%+v", d)
	}
	if d := Deletes("read", json.RawMessage(`{"path":"a"}`), "/w", "/h"); !d.Empty() {
		t.Errorf("%+v", d)
	}
}

func TestInterceptTrash(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.log", "b.log"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for cmd, want := range map[string]string{
		"trash a.txt 'My File.pdf'": `{"paths":["a.txt","My File.pdf"]}`,
		"/usr/bin/trash -- -odd":    `{"paths":["-odd"]}`,
		"trash *.log":               `{"paths":["` + filepath.Join(dir, "a.log") + `","` + filepath.Join(dir, "b.log") + `"]}`,
		"trash -v a.txt":            "",
		"trash":                     "",
		"trash a && rm b":           "",
		"trash $FILE":               "",
		"trash a > out":             "",
		"cd x && trash a":           "",
		"trash *.none":              "",
		"rm a.txt":                  "",
	} {
		got, ok := InterceptTrash(cmd, dir)
		if want == "" {
			if ok {
				t.Errorf("%s: took it, %s", cmd, got)
			}
			continue
		}
		if !ok || string(got) != want {
			t.Errorf("%s: %s %v, want %s", cmd, got, ok, want)
		}
	}
}

func TestTrashMisuse(t *testing.T) {
	for cmd, want := range map[string]string{
		`cd /x && ls -la && trash "groceries.txt" && echo done`: TrashNotAloneRefused,
		`trash a; ls`:             TrashNotAloneRefused,
		`trash -v a.txt`:          TrashLoneRefused,
		`trash "$f"`:              TrashLoneRefused,
		`trash a.txt 2>/dev/null`: TrashLoneRefused,
		// Questions about trash move nothing.
		`command -v trash`: "",
		`which trash`:      "",
		`type trash`:       "",
		`trash --help`:     "",
		`trash`:            "",
		// The Trash folder however it is spelt.
		`ls ~/\.Trash`:                           TrashFolderRefused,
		`ls ~/.Tras?/`:                           TrashFolderRefused,
		`ls ~/.T""rash/`:                         TrashFolderRefused,
		`ls ~/.[Tt]rash`:                         TrashFolderRefused,
		`cd ~ && ls .Trash`:                      TrashFolderRefused,
		`cd && mv a .trash/`:                     TrashFolderRefused,
		`cd $HOME; ls -a .Trash`:                 TrashFolderRefused,
		`ls ~/*`:                                 "",
		`cd Docs && ls .Trash`:                   "",
		`ls | xargs trash`:                       TrashNotAloneRefused,
		`find . -name '*.log' -exec trash {} \;`: TrashNotAloneRefused,
		`sh -c 'trash a.txt'`:                    TrashNotAloneRefused,
		`sudo /usr/bin/trash a.txt 2>&1`:         TrashNotAloneRefused,
		`env FOO=1 trash a.txt > out`:            TrashNotAloneRefused,
		`echo "$(trash a.txt)"`:                  TrashNotAloneRefused,
		`osascript -e 'tell application "Finder" to delete POSIX file "/x/a"'`: TrashNotAloneRefused,
		`mkdir -p "$HOME/.Trash"`:           TrashFolderRefused,
		`mv groceries.txt ~/.Trash/`:        TrashFolderRefused,
		`ls -la ${HOME}/.trash`:             TrashFolderRefused,
		`rm -rf /Volumes/Disk/.Trashes/501`: TrashFolderRefused,
		`python3 -c "import os; os.rename('a', os.path.expanduser('~/.Trash/a'))"`: TrashFolderRefused,
		// Words that only mention it are left alone.
		`grep -r trash notes/`:            "",
		`git commit -m "empty the trash"`: "",
		`ls trash/ trash.txt my-trash`:    "",
		`cat notes.trash .trash-old`:      "",
		`echo ok && ls`:                   "",
		"cat > notes.md <<EOF\ntrash old drafts\nkeep ~/.Trash tidy\nEOF\nls":       "",
		"cat > a <<-'END'\n\ttrash x\n\tEND\ntrash y":                               TrashNotAloneRefused,
		`rsync -a --exclude .Trashes --exclude .Trash ~/Documents /Volumes/Backup/`: "",
		`tar --exclude='.Trash' -czf b.tgz .`:                                       "",
		`echo ".Trash" >> .gitignore`:                                               "",
		`echo "cleanup; trash is full" > log.txt`:                                   "",
		"ls `trash a`": TrashNotAloneRefused,
		`osascript -e 'tell application "Finder" to open POSIX file "/x/a"'`: "",
	} {
		got, refused := TrashMisuse(cmd)
		if got != want || refused != (want != "") {
			t.Errorf("%s: %v %q", cmd, refused, got)
		}
	}
}

// Every bash command the delete check reads as going to the Trash is refused, unless
// it is the lone trash the trash tool takes. So the delete check's Trash question is
// only ever asked about the trash and edit tools, whose moves really go there.
func TestEveryBashTrashIsTheTrashToolOrRefused(t *testing.T) {
	for _, cmd := range []string{
		"trash a", "trash a b && ls", "cd x; trash a", "ls | xargs trash", "parallel trash ::: a",
		"find . -exec trash {} +", "bash -lc 'trash a'", "nohup trash a", "timeout 5 trash a",
		"command trash a", "exec /usr/bin/trash a", "if true; then trash a; fi",
		`osascript -e 'tell app "Finder" to delete (POSIX file "/a")'`,
	} {
		input, _ := json.Marshal(map[string]string{"command": cmd})
		if !Deletes("bash", input, "/w", "/h").Trash {
			t.Errorf("%s: not read as a Trash", cmd)
			continue
		}
		_, lone := InterceptTrash(cmd, "/w")
		_, refused := TrashMisuse(cmd)
		if !lone && !refused {
			t.Errorf("%s: taken %v, refused %v", cmd, lone, refused)
		}
	}
}

// An edit's workdir is read as the edit tool reads it, under the working folder even
// when written as an absolute path, and its moves are read as a mv's.
func TestDeletesReadsAnEditAsTheEditToolDoes(t *testing.T) {
	patch := "*** Begin Patch\n*** Delete File: old.txt\n*** End Patch"
	in, _ := json.Marshal(map[string]string{"patch": patch, "workdir": "/Sub"})
	if d := Deletes("edit", in, "/w", "/h"); !slices.Equal(d.Paths, []string{"/w/Sub/old.txt"}) {
		t.Errorf("absolute workdir: %+v", d)
	}
	patch = "*** Begin Patch\n*** Update File: notes.txt\n*** Move to: /elsewhere/notes.txt\n@@\n-a\n+b\n*** End Patch"
	in, _ = json.Marshal(map[string]string{"patch": patch})
	d := Deletes("edit", in, "/w", "/h")
	if d.Trash || len(d.Paths) != 0 || !slices.Equal(d.Moves, []Move{{From: "/w/notes.txt", Word: "notes.txt", To: "/elsewhere/notes.txt"}}) {
		t.Errorf("a move: %+v", d)
	}
}

// Every way of running trash that omni can see is either the lone trash the trash tool
// takes or refused, whether or not the delete check reads it as a Trash: nothing runs
// trash in bash where it would reach the Trash unasked.
func TestEveryWayOfRunningTrashIsTakenOrRefused(t *testing.T) {
	for _, cmd := range []string{
		"trash a", "trash a b && ls", "ls; trash a", "trash a | cat", "trash -v a", `trash "$f"`, "trash a 2>/dev/null",
		"sudo trash a", "env X=1 trash a", "/usr/bin/trash a", `echo "$(trash a)"`, "ls `trash a`", "x=$(trash a)",
		"xargs trash < list", "find . -exec trash {} ;", "sh -c 'trash a'", "zsh -c \"trash a\"",
		"ls ~/.Trash", `ls ~/.T""rash`, "cd ~ && ls .Trash",
	} {
		_, lone := InterceptTrash(cmd, "/w")
		_, refused := TrashMisuse(cmd)
		if !lone && !refused {
			t.Errorf("%s: neither taken nor refused", cmd)
		}
	}
}

// Emptying a file throws its content away as deleting it does, and is read as a
// delete; writing something into it is an edit.
func TestDeletesReadsAFileEmptied(t *testing.T) {
	for cmd, want := range map[string][]string{
		"> notes.txt":                       {"/w/notes.txt"},
		": > notes.txt":                     {"/w/notes.txt"},
		"ls; true >| 'a b.txt'":             {"/w/a b.txt"},
		"truncate -s 0 notes.txt":           {"/w/notes.txt"},
		"truncate --size 0 a b":             {"/w/a", "/w/b"},
		"cp /dev/null notes.txt":            {"/w/notes.txt"},
		"cp /dev/null a b dir/":             {"/w/dir/null"},
		"cp a /dev/null dir":                {"/w/dir/null"},
		"cp -t dir /dev/null":               {"/w/dir/null"},
		"cp -rt dir /dev/null":              {"/w/dir/null"},
		"cp -tdir /dev/null":                {"/w/dir/null"},
		"cp -S.t /dev/null victim":          {"/w/victim"},
		"cp --target dir /dev/null":         {"/w/dir/null"},
		"cp --t=dir /dev/null":              {"/w/dir/null"},
		"cp --target-directory=d /dev/null": {"/w/d/null"},
		"cp a b dir/":                       nil,
		"echo hi > notes.txt":               nil,
		"sort a >> b":                       nil,
		"cp a.txt b.txt":                    nil,
		"cat x 2>/dev/null":                 nil,
		// The folder a cd went to, escapes and the other ways of writing nothing.
		// Where the command started is named as well, in case the cd went elsewhere.
		"cd Drafts && > notes.txt": {"/w/Drafts/notes.txt", "/w/notes.txt"},
		"cd ./- && > notes.txt":    {"/w/-/notes.txt", "/w/notes.txt"},
		"> notes\\ x.txt":          {"/w/notes x.txt"},
		"{ > f; }":                 {"/w/f"},
		"if true; then > f; fi":    {"/w/f"},
		"! > f":                    {"/w/f"},
		"2> f":                     {"/w/f"},
		"cat /dev/null > f":        {"/w/f"},
		"printf '' > f":            {"/w/f"},
		"dd if=/dev/null of=f":     {"/w/f"},
		"ls 2>&1":                  nil,
		"printf 'x' > f":           nil,
		// The target is the word the shell reads, quotes joined.
		"> 'a'\"b\"":      {"/w/ab"},
		"> a\"b c\"":      {"/w/ab c"},
		": > 'x y'z;rm q": {"/w/q", "/w/x yz"},
	} {
		input, _ := json.Marshal(map[string]string{"command": cmd})
		d := Deletes("bash", input, "/w", "/h")
		if !slices.Equal(d.Paths, want) || d.Trash {
			t.Errorf("%s: %+v, want %v", cmd, d, want)
		}
	}
	// After a cd the text can't follow, the redirect is unsure, not guessed.
	for _, cmd := range []string{"(cd Drafts) ; > notes.txt", "cd Drafts || > notes.txt"} {
		input, _ := json.Marshal(map[string]string{"command": cmd})
		if d := Deletes("bash", input, "/w", "/h"); len(d.Paths) != 0 || len(d.Unsure) == 0 {
			t.Errorf("%s: %+v, want unsure", cmd, d)
		}
	}
	// Into a folder nobody can name from the text, it is unsure there, and the file
	// where the command started is named.
	for _, cmd := range []string{"cd \"$D\" && > notes.txt", "cd - && > notes.txt", "popd && > notes.txt"} {
		input, _ := json.Marshal(map[string]string{"command": cmd})
		if d := Deletes("bash", input, "/w", "/h"); !slices.Equal(d.Paths, []string{"/w/notes.txt"}) || len(d.Unsure) == 0 {
			t.Errorf("%s: %+v, want unsure", cmd, d)
		}
	}
}

// cd tracking: a folder the text can't name is unsure, a cd that may fail leaves
// the commands after it where they were as well, and another shell's cd doesn't
// move this one.
func TestDeletesFollowsCdAsFarAsTheTextSays(t *testing.T) {
	for _, c := range []struct {
		cmd    string
		paths  []string
		unsure bool
	}{
		{"cd - ; rm a", []string{"/w/a"}, true},
		{"cd a && cd - && rm b", nil, true},
		{"pushd a && popd && rm b", nil, true},
		{"pushd a && rm b", []string{"/w/a/b"}, false},
		{"pushd && rm b", nil, true},
		{"pushd -n a && rm b", []string{"/w/b"}, false},
		{"pushd -n a; popd -n && rm b", []string{"/w/b"}, false},
		{"pushd a -n && rm b", []string{"/w/a/b"}, false},
		{"builtin cd a && rm b", []string{"/w/a/b"}, false},
		{"sh -c 'cd a' && rm b", []string{"/w/b"}, false},
		{"sh -c 'cd a; rm b'", []string{"/w/a/b", "/w/b"}, false},
		// eval's cd moves this shell; a cd inside it is read as one that may fail.
		{"eval 'cd a' && rm b", []string{"/w/a/b", "/w/b"}, false},
		{"cd a; cd b && rm c", []string{"/w/a/b/c", "/w/b/c"}, false},
		{"cd a && rm b; rm c", []string{"/w/a/b", "/w/a/c", "/w/c"}, false},
		{"cd x && cd y || rm f", []string{"/w/x/y/f", "/w/x/f", "/w/f"}, false},
		{"! cd x && rm f", []string{"/w/x/f", "/w/f"}, false},
		{"cd /abs; mv f $TMPDIR/", []string{"/abs/f", "/w/f"}, false},
		{"cd x; find . -delete", []string{"/w/x", "/w"}, false},
		{"cd a || cd b && rm f", []string{"/w/a/b/f", "/w/b/f", "/w/a/f", "/w/f"}, false},
		{"true | cd a && rm f", []string{"/w/f"}, false},
	} {
		input, _ := json.Marshal(map[string]string{"command": c.cmd})
		d := Deletes("bash", input, "/w", "/h")
		got := slices.Clone(d.Paths)
		slices.Sort(got)
		want := slices.Clone(c.paths)
		slices.Sort(want)
		if !slices.Equal(got, want) || (len(d.Unsure) > 0) != c.unsure {
			t.Errorf("%s: %+v, want %v unsure=%v", c.cmd, d, c.paths, c.unsure)
		}
	}
}
