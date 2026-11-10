//go:build unix

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func runRead(t *testing.T, env Env, in readInput) (readOutput, Result) {
	t.Helper()
	res, err := Read{}.Run(context.Background(), newCall(t, "read", in), env)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var out readOutput
	if !res.IsError {
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, res
}

func numbered(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func TestReadWholeFile(t *testing.T) {
	env, sink := newEnv(t)
	writeFile(t, env.Workspace, "a.txt", "one\n\nthree\n")
	out, _ := runRead(t, env, readInput{Path: "a.txt"})
	if out.Content != "1\tone\n2\t\n3\tthree\n" {
		t.Errorf("content %q", out.Content)
	}
	if out.StartLine != 1 || out.EndLine != 3 || out.TotalLines == nil || *out.TotalLines != 3 {
		t.Errorf("got %+v", out)
	}
	if out.NextOffset != 0 || out.Note != "" {
		t.Errorf("got %+v", out)
	}
	call := sink.lastCall(t)
	if call.Status != "completed" || call.ToolKind != "read" || len(call.Locations) != 1 || call.Locations[0].Path != "a.txt" {
		t.Errorf("logged %+v", call)
	}
}

func TestReadKeepsLineShapes(t *testing.T) {
	tests := []struct {
		name, file, want string
		total            int
	}{
		{"empty", "", "", 0},
		{"no final newline", "a\nb", "1\ta\n2\tb\n", 2},
		{"only a newline", "\n", "1\t\n", 1},
		{"crlf", "a\r\nb\r\n", "1\ta\r\n2\tb\r\n", 2},
		{"invalid utf-8", "a\xff\n", "1\ta\uFFFD\n", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, _ := newEnv(t)
			writeFile(t, env.Workspace, "f", tt.file)
			out, _ := runRead(t, env, readInput{Path: "f"})
			if out.Content != tt.want || *out.TotalLines != tt.total {
				t.Errorf("got %q, %d lines", out.Content, *out.TotalLines)
			}
		})
	}
}

func TestReadAbsolutePath(t *testing.T) {
	env, _ := newEnv(t)
	path := writeFile(t, t.TempDir(), "elsewhere", "x\n")
	out, _ := runRead(t, env, readInput{Path: path})
	if out.Content != "1\tx\n" {
		t.Errorf("content %q", out.Content)
	}
}

func TestReadPagesThroughAFile(t *testing.T) {
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "f", numbered(25))

	var seen []string
	offset := 1
	pages := 0
	for {
		out, _ := runRead(t, env, readInput{Path: "f", Offset: offset, Limit: 10})
		pages++
		seen = append(seen, out.Content)
		if out.NextOffset == 0 {
			if *out.TotalLines != 25 {
				t.Errorf("total %d", *out.TotalLines)
			}
			break
		}
		if !strings.Contains(out.Note, fmt.Sprintf("offset=%d", out.NextOffset)) {
			t.Errorf("note %q", out.Note)
		}
		offset = out.NextOffset
	}
	if pages != 3 {
		t.Errorf("%d pages", pages)
	}
	var want strings.Builder
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&want, "%d\tline %d\n", i, i)
	}
	if got := strings.Join(seen, ""); got != want.String() {
		t.Errorf("pages joined to %q", got)
	}
}

func TestReadExactLimitIsNotTruncated(t *testing.T) {
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "f", numbered(10))
	out, _ := runRead(t, env, readInput{Path: "f", Limit: 10})
	if out.NextOffset != 0 || out.TotalLines == nil {
		t.Errorf("got %+v", out)
	}
}

func TestReadDefaultLimit(t *testing.T) {
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "f", numbered(defaultReadLines+1))
	out, _ := runRead(t, env, readInput{Path: "f"})
	if out.EndLine != defaultReadLines || out.NextOffset != defaultReadLines+1 || out.TotalLines != nil {
		t.Errorf("got %+v", out)
	}
}

func TestReadByteCapMovesToNextPage(t *testing.T) {
	env, _ := newEnv(t)
	line := strings.Repeat("x", 500) + "\n"
	writeFile(t, env.Workspace, "f", strings.Repeat(line, 500))
	out, _ := runRead(t, env, readInput{Path: "f", Limit: 500})
	if len(out.Content) > maxReadBytes+maxReadLineBytes {
		t.Errorf("content is %d bytes", len(out.Content))
	}
	if out.NextOffset != out.EndLine+1 || out.NextOffset < 2 {
		t.Errorf("got end %d, next %d", out.EndLine, out.NextOffset)
	}
}

func TestReadCutsLongLines(t *testing.T) {
	env, _ := newEnv(t)
	// Past the reader's buffer, and placed so the cut lands inside a rune.
	long := "x" + strings.Repeat("é", 300_000)
	writeFile(t, env.Workspace, "f", "short\n"+long+"\nafter\n")
	out, _ := runRead(t, env, readInput{Path: "f"})
	if *out.TotalLines != 3 {
		t.Fatalf("got %+v", out)
	}
	lines := strings.Split(out.Content, "\n")
	cut := len(long) - maxReadLineBytes + 1
	want := fmt.Sprintf(" [... line cut, %d bytes more ...]", cut)
	if !strings.HasSuffix(lines[1], want) {
		t.Errorf("line ends %q, want %q", lines[1][len(lines[1])-50:], want)
	}
	if strings.Contains(out.Content, "\uFFFD") {
		t.Error("a rune was split")
	}
	if lines[2] != "3\tafter" {
		t.Errorf("next line %q", lines[2])
	}
	if !strings.Contains(out.Note, "1 long line cut") {
		t.Errorf("note %q", out.Note)
	}
}

func TestReadRefuses(t *testing.T) {
	env, sink := newEnv(t)
	writeFile(t, env.Workspace, "f", "a\nb\n")
	writeFile(t, env.Workspace, "bin", "ab\x00cd")
	writeFile(t, env.Workspace, "dir/x", "")

	tests := []struct {
		name string
		in   readInput
		want string
	}{
		{"no path", readInput{}, "path is required"},
		{"missing", readInput{Path: "nope"}, "no such file"},
		{"binary", readInput{Path: "bin"}, "binary file (5 bytes)"},
		{"past the end", readInput{Path: "f", Offset: 9}, "past the end of f (2 lines)"},
		{"negative offset", readInput{Path: "f", Offset: -1}, "negative"},
		{"negative limit", readInput{Path: "f", Limit: -1}, "negative"},
		{"device", readInput{Path: "/dev/zero"}, "not a regular file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, res := runRead(t, env, tt.in)
			if msg := errorOf(t, res); !strings.Contains(msg, tt.want) {
				t.Errorf("message %q", msg)
			}
			if status := sink.lastCall(t).Status; status != "failed" {
				t.Errorf("status %q", status)
			}
		})
	}
}

func TestReadDoesNotHangOnAFifo(t *testing.T) {
	env, _ := newEnv(t)
	path := filepath.Join(env.Workspace, "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	finished := make(chan Result, 1)
	go func() {
		_, res := runRead(t, env, readInput{Path: "fifo"})
		finished <- res
	}()
	select {
	case res := <-finished:
		if msg := errorOf(t, res); !strings.Contains(msg, "not a regular file") {
			t.Errorf("message %q", msg)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("read blocked on a FIFO")
	}
}

func TestReadHonoursCancel(t *testing.T) {
	env, sink := newEnv(t)
	writeFile(t, env.Workspace, "f", "a\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Read{}.Run(ctx, newCall(t, "read", readInput{Path: "f"}), env)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if status := sink.lastCall(t).Status; status != "cancelled" {
		t.Errorf("status %q", status)
	}
}

type recordingObserver struct {
	seen map[string]string
}

func (o *recordingObserver) Observe(path string, data []byte) {
	if o.seen == nil {
		o.seen = make(map[string]string)
	}
	o.seen[path] = string(data)
}

func TestReadObserverGetsTheWholeFile(t *testing.T) {
	env, _ := newEnv(t)
	body := numbered(50)
	path := writeFile(t, env.Workspace, "f", body)
	writeFile(t, env.Workspace, "empty", "")

	var o recordingObserver
	res, err := Read{Observer: &o}.Run(context.Background(), newCall(t, "read", readInput{Path: "f", Offset: 3, Limit: 2}), env)
	if err != nil {
		t.Fatal(err)
	}
	var out readOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if out.Content != "3\tline 3\n4\tline 4\n" || out.NextOffset != 5 {
		t.Errorf("got %+v", out)
	}
	if o.seen[path] != body {
		t.Errorf("observed %d bytes under %q", len(o.seen[path]), path)
	}

	if _, err := (Read{Observer: &o}).Run(context.Background(), newCall(t, "read", readInput{Path: "empty"}), env); err != nil {
		t.Fatal(err)
	}
	if got, ok := o.seen[filepath.Join(env.Workspace, "empty")]; !ok || got != "" {
		t.Errorf("empty file: %q, %v", got, ok)
	}
}

func TestReadObserverHearsOnlyOfSuccess(t *testing.T) {
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "f", "a\n")
	writeFile(t, env.Workspace, "bin", "a\x00")
	var o recordingObserver
	for _, in := range []readInput{{Path: "bin"}, {Path: "nope"}, {Path: "f", Offset: 9}} {
		res, err := Read{Observer: &o}.Run(context.Background(), newCall(t, "read", in), env)
		if err != nil || !res.IsError {
			t.Fatalf("%+v: got %s, %v", in, res.Output, err)
		}
	}
	if len(o.seen) != 0 {
		t.Errorf("observed %v", o.seen)
	}
}

func TestReadObserverSkipsHugeFiles(t *testing.T) {
	env, _ := newEnv(t)
	path := writeFile(t, env.Workspace, "f", strings.Repeat("first\n", binarySniffBytes))
	if err := os.Truncate(path, maxObservedBytes+1); err != nil {
		t.Fatal(err)
	}
	var o recordingObserver
	res, err := Read{Observer: &o}.Run(context.Background(), newCall(t, "read", readInput{Path: "f", Limit: 1}), env)
	if err != nil || res.IsError {
		t.Fatalf("got %s, %v", res.Output, err)
	}
	if !strings.Contains(string(res.Output), "first") {
		t.Errorf("output %s", res.Output)
	}
	if len(o.seen) != 0 {
		t.Error("a huge file was observed")
	}
}

func TestReadRelativePathNeedsAWorkspace(t *testing.T) {
	env, _ := newEnv(t)
	env.Workspace = ""
	_, res := runRead(t, env, readInput{Path: "f"})
	if msg := errorOf(t, res); !strings.Contains(msg, "no workspace") {
		t.Errorf("message %q", msg)
	}
}

func TestReadLabelReplacesLineNumbers(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("x", maxReadLineBytes+1)
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("one\n"+long+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := Read{Label: func(n int, line []byte) string { return fmt.Sprintf("L%d:%d|", n, len(line)) }}
	res, err := r.Run(context.Background(), Call{ID: "c", Name: "read", Input: json.RawMessage(`{"path":"f"}`)}, Env{Workspace: dir, Sandbox: Unconfined{}, Sink: &recordingSink{}})
	if err != nil {
		t.Fatal(err)
	}
	var out readOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	// The long line has an anchor made from all of it, and is shown cut.
	if !strings.HasPrefix(out.Content, fmt.Sprintf("L1:3|one\nL2:%d|xxx", len(long))) ||
		!strings.Contains(out.Content, "[... line cut, 1 byte more ...]") || strings.Contains(out.Content, long) {
		t.Fatalf("%.80q", out.Content)
	}
	if !strings.Contains(out.Note, "1 long line cut") {
		t.Errorf("note %q", out.Note)
	}
}

// A file that is one line has only one check between lines, so the check has to
// be inside the line too.
func TestReadStopsInsideOneHugeLine(t *testing.T) {
	env, _ := newEnv(t)
	path := filepath.Join(env.Workspace, "sparse")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(strings.Repeat("a", 9000)); err != nil { // past the binary sniff
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 40); err != nil {
		t.Skip(err)
	}
	f.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Read{}.Run(ctx, newCall(t, "read", readInput{Path: path, Offset: 2}), env)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("read outlived its context")
	}
}

func TestReadOfADirectoryListsIt(t *testing.T) {
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "dir/b.txt", "")
	writeFile(t, env.Workspace, "dir/a/x", "")
	writeFile(t, env.Workspace, "dir/.hid", "")
	out, res := runRead(t, env, readInput{Path: "dir"})
	if res.IsError {
		t.Fatalf("%s", res.Output)
	}
	if out.Content != ".hid\na/\nb.txt\n" || !strings.Contains(out.Note, "a directory listing (3 entries), not file contents") {
		t.Errorf("got %+v", out)
	}
}

func TestReadOfABigDirectoryIsCutAndSaysSo(t *testing.T) {
	env, _ := newEnv(t)
	for i := 0; i < maxListedEntries+5; i++ {
		writeFile(t, env.Workspace, fmt.Sprintf("big/f%04d", i), "")
	}
	out, _ := runRead(t, env, readInput{Path: "big"})
	if n := strings.Count(out.Content, "\n"); n != maxListedEntries {
		t.Errorf("%d entries", n)
	}
	if !strings.Contains(out.Note, "cut at 200 of 205 entries") || out.TotalLines != nil {
		t.Errorf("got note %q", out.Note)
	}
}

func TestReadAnchorsALongLineFromAllOfIt(t *testing.T) {
	env, _ := newEnv(t)
	long := strings.Repeat("y", 5000)
	writeFile(t, env.Workspace, "f", "a\n"+long+"\n")
	r := Read{Label: func(n int, line []byte) string { return fmt.Sprintf("%d:%d|", n, len(line)) }}
	res, err := r.Run(context.Background(), newCall(t, "read", readInput{Path: "f"}), env)
	if err != nil {
		t.Fatal(err)
	}
	var out readOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	want := "1:1|a\n2:5000|" + strings.Repeat("y", maxReadLineBytes) + " [... line cut, 3000 bytes more ...]\n"
	if out.Content != want {
		t.Errorf("%.80q", out.Content)
	}
}
