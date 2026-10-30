package edit

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/tools"
)

var patchSeeds = []string{
	"*** Begin Patch\n*** Update File: f\n@@ a\n b\n-c\n+d\n*** End of File\n*** End Patch",
	"*** Begin Patch\n*** Add File: a\n+x\n*** Delete File: b\n*** Update File: c\n*** Move to: d\n*** End Patch",
	"<<'EOF'\n*** Begin Patch\n*** Update File: f\n-a\n+b\n*** End Patch\nEOF",
	"```\n*** Begin Patch\n```",
	"*** Begin Patch\n*** Update File: f\n@@ -1,3 +1,4 @@\n*** End Patch",
	"*** Begin Patch\r\n*** Update File: f\r\n\r\n \r\n*** End Patch\r\n",
	"*** Begin Patch",
	"",
	"\n",
	"<<EOF",
	"```",
}

func FuzzParsePatch(f *testing.F) {
	for _, s := range patchSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		ops, fail := parsePatch(text)
		if fail != nil {
			if ops != nil {
				t.Fatal("failure with ops")
			}
			if fail.Code == "" || fail.Message == "" {
				t.Fatalf("empty failure: %+v", fail)
			}
			return
		}
		if len(ops) == 0 {
			t.Fatal("success with no ops")
		}
		for _, o := range ops {
			if o.path == "" {
				t.Fatal("op with no path")
			}
			if o.kind == opUpdate && len(o.hunks) == 0 && o.moveTo == "" {
				t.Fatal("update with nothing to do")
			}
		}
		// Cleaning a clean patch changes nothing, so a retry fingerprints the same.
		once := cleanPatch(text)
		if again := cleanPatch(once); again != once {
			t.Fatalf("cleanPatch isn't idempotent: %q then %q", once, again)
		}
	})
}

// checkSplices checks what every edit promises: sorted, in range, and every
// byte outside a splice survives.
func checkSplices(t *testing.T, data []byte, splices []splice) {
	t.Helper()
	at := 0
	for _, s := range splices {
		if s.off < at || s.end < s.off || s.end > len(data) {
			t.Fatalf("bad splice %+v after %d in %d bytes", s, at, len(data))
		}
		at = s.end
	}
	out := applySplices(data, splices)
	rest := out
	at = 0
	for _, s := range splices {
		kept := data[at:s.off]
		if !bytes.HasPrefix(rest, kept) {
			t.Fatalf("bytes before offset %d changed", s.off)
		}
		rest = rest[len(kept):]
		if !bytes.HasPrefix(rest, s.repl) {
			t.Fatalf("replacement at %d is missing", s.off)
		}
		rest = rest[len(s.repl):]
		at = s.end
	}
	if !bytes.Equal(rest, data[at:]) {
		t.Fatal("tail changed")
	}
}

func FuzzApplyPatch(f *testing.F) {
	for _, s := range patchSeeds {
		f.Add([]byte("a\r\nb\nc"), s)
		f.Add([]byte("f\n\n\xff\n"), s)
	}
	f.Add([]byte("a\nb\nc\n"), "*** Begin Patch\n*** Update File: f\n@@ a\n+x\n@@\n-c\n+d\n*** End Patch")
	f.Add([]byte("a\nb"), "*** Begin Patch\n*** Update File: f\n a\n-b\n*** End Patch")
	f.Add([]byte("x\n"), "*** Begin Patch\n*** Update File: f\n \n-x\n \n*** End Patch")
	f.Fuzz(func(t *testing.T, content []byte, text string) {
		ops, fail := parsePatch(text)
		if fail != nil {
			return
		}
		for _, o := range ops {
			if len(o.hunks) == 0 {
				continue
			}
			tf := newTextFile(content)
			splices, fail := applyHunks(tf, "f", o.hunks)
			if fail != nil || sortSplices(splices) {
				continue
			}
			checkSplices(t, content, splices)
		}
	})
}

func FuzzStrReplace(f *testing.F) {
	f.Add([]byte("a\r\nb\nc"), "a\nb", "x\ny", false)
	f.Add([]byte("aaa"), "a", "", true)
	f.Add([]byte("\xff\xfe"), "�", "é", true)
	f.Fuzz(func(t *testing.T, content []byte, old, repl string, all bool) {
		if old == "" {
			return
		}
		tf := newTextFile(content)
		splices, fail := replaceString(tf, "f", old, repl, all)
		if fail != nil {
			if fail.Code != CodeNoMatch && fail.Code != CodeAmbiguous {
				t.Fatalf("unexpected %s", fail.Code)
			}
			return
		}
		if sortSplices(splices) {
			t.Fatal("hits overlap")
		}
		checkSplices(t, content, splices)
	})
}

func FuzzHashline(f *testing.F) {
	f.Add([]byte("a\nb\nc"), `{"path":"f","edits":[{"start":"1:aaa","text":"x"}]}`)
	f.Add([]byte("a\r\n\n"), `{"path":"f","edits":[{"after":"0","text":"x\n"},{"before":"2:abc","text":"y"}]}`)
	f.Fuzz(func(t *testing.T, content []byte, input string) {
		// Real anchors for this content, so inputs get past validation.
		tf := newTextFile(content)
		for i := range min(len(tf.lines), 8) {
			input = strings.ReplaceAll(input, "@"+string(rune('0'+i)), tf.anchor(i))
		}
		req, fail := parseInput(json.RawMessage(input))
		if fail != nil || req.format != FormatHashline || req.ops[0].compute == nil {
			return
		}
		splices, fail := req.ops[0].compute(tf)
		if fail != nil || sortSplices(splices) {
			return
		}
		checkSplices(t, content, splices)
		if got := RenderAnchors(content); !utf8.ValidString(got) {
			t.Fatal("anchors aren't valid UTF-8")
		}
	})
}

func FuzzInterceptShell(f *testing.F) {
	f.Add("apply_patch <<'EOF'\n*** Begin Patch\n*** End Patch\nEOF")
	f.Add("cd a && apply_patch <<EOF\n*** Begin Patch\nEOF")
	f.Add("*** Begin Patch")
	f.Fuzz(func(t *testing.T, cmd string) {
		raw, ok := InterceptShell(cmd)
		if !ok {
			return
		}
		var in rawInput
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatalf("bad JSON: %v", err)
		}
		if !strings.HasPrefix(strings.TrimSpace(in.Patch), beginPatch) {
			t.Fatalf("intercepted something that isn't a patch: %q", cmd)
		}
	})
}

// FuzzRun drives the whole tool. Whatever arrives, it never writes outside the
// workspace, never leaves a temp file, and a failure leaves the file alone.
func FuzzRun(f *testing.F) {
	for _, s := range patchSeeds {
		f.Add([]byte("a\nb\nc\n"), s)
	}
	f.Add([]byte("a\n"), `{"path":"f","old_str":"a","new_str":"b"}`)
	f.Add([]byte("a\n"), `{"path":"../f","old_str":"a","new_str":"b"}`)
	f.Add([]byte("a\n"), `{"path":"f","edits":[{"after":"0","text":"b"}]}`)
	f.Fuzz(func(t *testing.T, content []byte, input string) {
		outer := t.TempDir()
		dir := filepath.Join(outer, "ws")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "f")
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
		l := NewLedger()
		l.Observe(path, content)
		res, err := New(l).Run(context.Background(), tools.Call{Input: json.RawMessage(input)}, tools.Env{Workspace: dir, Sandbox: bound(t, dir), Sink: &sink{}})
		if err != nil {
			t.Fatal(err)
		}
		if !json.Valid(res.Output) {
			t.Fatalf("result isn't JSON: %q", res.Output)
		}
		if res.IsError {
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, content) {
				t.Fatalf("a refused edit changed the file: %q, %v", got, err)
			}
		}
		entries, err := os.ReadDir(filepath.Dir(dir))
		if err != nil || len(entries) != 1 {
			t.Fatalf("wrote beside the workspace: %v %v", entries, err)
		}
		filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && strings.HasPrefix(d.Name(), ".omni-edit-") {
				t.Fatalf("temp file left: %s", p)
			}
			return nil
		})
	})
}
