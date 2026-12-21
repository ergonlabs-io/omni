//go:build unix

package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// spillOf is the file a command's output went to.
func spillOf(t *testing.T, out bashOutput) string {
	t.Helper()
	if out.OutputFile == "" {
		t.Fatalf("no spill file: %+v", out)
	}
	data, err := os.ReadFile(out.OutputFile)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) != out.OutputBytes {
		t.Errorf("the file is %d bytes, and the result says %d", len(data), out.OutputBytes)
	}
	return string(data)
}

func TestForegroundOutputIsRedacted(t *testing.T) {
	t.Setenv("MY_API_TOKEN", "value-of-a-fake-token")
	env, _ := newEnv(t)
	out, res := runBash(t, newBash(t), env, bashInput{Command: `echo "$MY_API_TOKEN"
		printf 'key=sk-ant-api03-'; sleep 0.05; printf 'FAKEFAKEFAKEFAKEFAKE\n'
		echo 'password: hunter2hunter2'
		echo 'https://me:hunter2hunter2@example.test/x'
		echo 'Authorization: Bearer abcdefghijklmnopqrstuvwxyz'
		echo ghp_0123456789abcdefghijklmnopqrstuvwxyz
		echo '-----BEGIN RSA PRIVATE KEY-----'; echo 'MIIEfakefakefake'; echo '-----END RSA PRIVATE KEY-----'
		echo the end`})
	for _, secret := range []string{"FAKEFAKE", "sk-ant", "value-of-a-fake-token", "hunter2", "abcdefghijklmnop", "ghp_", "MIIEfake"} {
		if strings.Contains(string(res.Output), secret) {
			t.Errorf("%q reached the result:\n%s", secret, res.Output)
		}
	}
	if !strings.HasSuffix(out.Output, "the end\n") || !strings.Contains(out.Note, redacted) {
		t.Errorf("%+v", out)
	}
}

func TestCleanOutputIsLeftExactlyAsItWas(t *testing.T) {
	env, _ := newEnv(t)
	out, _ := runBash(t, newBash(t), env, bashInput{Command: `printf 'a\n\n  b\r\nno end'`})
	if out.Output != "a\n\n  b\r\nno end" || out.OutputBytes != int64(len(out.Output)) || out.Note != "" {
		t.Errorf("%+v", out)
	}
	c := newCapture(100, "")
	c.redact = newRedactor(nil)
	raw := "bad \xff byte\n"
	fmt.Fprint(c, raw)
	c.close()
	if snap := c.snapshot(); snap.total != int64(len(raw)) || snap.changed {
		t.Errorf("%+v", snap)
	}
}

// Wherever a secret lands, against the ends of the result and however the pipe cut it
// up, none of it is in the result or the file.
func TestASecretIsWholeWhereverItLands(t *testing.T) {
	half := maxBashOutput / 2
	for _, at := range []int{0, half - 10, half - 1, half, 40_000, 70_000, 79_990} {
		for _, size := range []int{1, 7, 4096} {
			text := strings.Repeat("x", at) + "\n" + fakeKey + "\n" + strings.Repeat("y", 80_000-at) + "\n"
			c := newCapture(maxBashOutput, t.TempDir())
			c.redact = newRedactor(nil)
			for rest := text; rest != ""; {
				n := min(size, len(rest))
				fmt.Fprint(c, rest[:n])
				rest = rest[n:]
			}
			c.close()
			snap := c.snapshot()
			data, err := os.ReadFile(snap.file)
			if err != nil {
				t.Fatal(err)
			}
			for _, kept := range []string{snap.text, string(data)} {
				if strings.Contains(kept, "FAKE") || strings.Contains(kept, "sk-ant") || strings.Contains(kept, "api03") {
					t.Fatalf("at %d, writes of %d: part of the key got through", at, size)
				}
			}
			if !strings.Contains(string(data), redacted) || !snap.changed {
				t.Errorf("at %d, writes of %d: the file has no sign of it", at, size)
			}
		}
	}
}

func TestSpillFileHoldsWhatTheResultWasRedactedTo(t *testing.T) {
	b := newBash(t)
	b.OutputDir = t.TempDir()
	env, _ := newEnv(t)
	command := fmt.Sprintf(`echo first %[1]s; head -c 50000 /dev/zero | tr '\0' 'x'; echo; echo middle %[1]s; head -c 50000 /dev/zero | tr '\0' 'y'; echo; echo last %[1]s`, fakeKey)
	out, _ := runBash(t, b, env, bashInput{Command: command})
	data := spillOf(t, out)
	if strings.Contains(data, "FAKE") || strings.Contains(out.Output, "FAKE") {
		t.Fatal("the key reached the file or the result")
	}
	if !strings.Contains(data, "middle "+redacted) || !strings.Contains(out.Note, redacted) {
		t.Errorf("note %q", out.Note)
	}
	if !strings.HasPrefix(data, out.Output[:100]) || !strings.HasSuffix(data, out.Output[len(out.Output)-100:]) {
		t.Error("the file and the result differ")
	}
	mode, err := os.Stat(out.OutputFile)
	if err != nil || mode.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", mode, err)
	}
}

// One long line, as minified JSON is, gets cut somewhere that isn't in the value.
func TestALineTooLongToWaitForIsCutBetweenValues(t *testing.T) {
	for pad := -64; pad <= 64; pad += 8 {
		line := `{"a":1}` + strings.Repeat(",", 1) + strings.Repeat(`"b":2,`, (maxTaskLine+pad)/6) + `"token":"` + fakeKey + `","c":3}` + "\n"
		c := newCapture(maxBashOutput, t.TempDir())
		c.redact = newRedactor(nil)
		fmt.Fprint(c, line)
		c.close()
		snap := c.snapshot()
		data, err := os.ReadFile(snap.file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "FAKE") {
			t.Errorf("pad %d: the key got through", pad)
		}
	}
	l, err := openOutputLog(t.TempDir(), "t", newRedactor(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	fmt.Fprint(l, strings.Repeat("word ", (maxTaskLine-5)/5)+"word "+fakeKey[:10])
	fmt.Fprint(l, fakeKey[10:]+"\n")
	l.close()
	got, err := ReadTaskOutput(l.dir, "t", 0, 2*maxTaskLine)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.Text, "FAKE") || strings.Contains(got.Text, "sk-ant") {
		t.Error("the key got through the log")
	}
}

func TestALastLineWithNoEndIsRedacted(t *testing.T) {
	env, _ := newEnv(t)
	out, _ := runBash(t, newBash(t), env, bashInput{Command: "printf %s " + fakeKey})
	if out.Output != redacted {
		t.Errorf("%+v", out)
	}
}

func TestOutputAfterTheEndIsNotKept(t *testing.T) {
	c := newCapture(100, "")
	c.redact = newRedactor(nil)
	fmt.Fprint(c, "sk-ant-api03-")
	c.close()
	if n, err := fmt.Fprint(c, "FAKEFAKEFAKEFAKE\n"); n != 17 || err != nil {
		t.Fatalf("%d, %v", n, err)
	}
	if text := c.snapshot().text; strings.Contains(text, "FAKE") {
		t.Errorf("%q", text)
	}
}

// Half a secret can be too short for any pattern, so what a kill may have cut goes.
func TestACancelKeepsNoHalfALine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(300*time.Millisecond, cancel)
	env, _ := newEnv(t)
	b := newBash(t)
	input := fmt.Sprintf(`{"command":%q}`, "echo whole; printf 'password: hunter2'; sleep 300")
	res, err := b.Run(ctx, Call{ID: "c1", Name: "bash", Input: []byte(input)}, env)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if text := string(res.Output); strings.Contains(text, "hunter2") || !strings.Contains(text, "whole") {
		t.Errorf("%s", text)
	}
}

func TestAKilledTaskKeepsNoHalfALine(t *testing.T) {
	b := newBash(t)
	env, _ := newEnv(t)
	id := background(t, b, env, "echo whole; printf 'password: hunter2'; sleep 300", "")
	outputOf(t, b, id, "whole\n")
	if _, err := b.Processes.Kill(id, true); err != nil {
		t.Fatal(err)
	}
	if text := outputOf(t, b, id, "whole\n"); strings.Contains(text, "hunter2") {
		t.Errorf("%q", text)
	}
}

func TestALoudCommandCanStillBeCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(500*time.Millisecond, cancel)
	env, _ := newEnv(t)
	b := newBash(t)
	b.OutputDir = t.TempDir()
	start := time.Now()
	res, err := b.Run(ctx, Call{ID: "c1", Name: "bash", Input: []byte(`{"command":"yes 'password: hunter2hunter2'"}`)}, env)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	// The bound catches a command that never stops (yes runs forever), not a slow
	// one: a loaded CI runner took 5.6s to stop it.
	if wall := time.Since(start); wall > 15*time.Second {
		t.Errorf("took %s", wall)
	}
	if strings.Contains(string(res.Output), "hunter2") {
		t.Error("the secret got through")
	}
}

func TestALoudCommandStillMovesAtItsDeadline(t *testing.T) {
	procs := &Processes{Dir: t.TempDir(), Grace: 200 * time.Millisecond}
	t.Cleanup(func() { _ = procs.Shutdown(context.Background()) })
	b := &Bash{Processes: procs, OutputDir: t.TempDir()}
	env, _ := newEnv(t)
	start := time.Now()
	out, res := runBash(t, b, env, bashInput{Command: "yes 'password: hunter2hunter2'", TimeoutMs: 300})
	if out.TaskID == "" {
		t.Fatalf("not moved: %s", res.Output[:min(len(res.Output), 200)])
	}
	if wall := time.Since(start); wall > 10*time.Second {
		t.Errorf("took %s", wall)
	}
	if strings.Contains(string(res.Output), "hunter2") {
		t.Error("the secret got through")
	}
}

// A command that moves in the middle of a key, or of a line, is the same stream to
// the redactor as one that didn't.
func TestAMoveKeepsWhatTheRedactorWasInTheMiddleOf(t *testing.T) {
	procs := &Processes{Dir: t.TempDir(), Grace: 200 * time.Millisecond}
	t.Cleanup(func() { _ = procs.Shutdown(context.Background()) })
	b := &Bash{Processes: procs}
	env, _ := newEnv(t)
	command := `echo '-----BEGIN PRIVATE KEY-----'; echo MIIEbefore; printf 'MIIE'; sleep 1
		echo during; echo MIIEafter; echo '-----END PRIVATE KEY-----'
		printf 'key=sk-ant-api03-'; sleep 0.05; printf 'FAKEFAKEFAKEFAKEFAKE\n'; echo the end; sleep 300`
	out, res := runBash(t, b, env, bashInput{Command: command, TimeoutMs: 300})
	if out.TaskID == "" {
		t.Fatalf("not moved: %s", res.Output)
	}
	text := outputOf(t, b, out.TaskID, "the end\n")
	for _, secret := range []string{"MIIE", "during", "FAKE"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q reached the log:\n%s", secret, text)
		}
	}
}

func TestAMoveKeepsALineThatHadNotEnded(t *testing.T) {
	procs := &Processes{Dir: t.TempDir(), Grace: 200 * time.Millisecond}
	t.Cleanup(func() { _ = procs.Shutdown(context.Background()) })
	b := &Bash{Processes: procs}
	env, _ := newEnv(t)
	out, res := runBash(t, b, env, bashInput{Command: "printf 'one '; sleep 1; echo two; sleep 300", TimeoutMs: 300})
	if out.TaskID == "" {
		t.Fatalf("not moved: %s", res.Output)
	}
	outputOf(t, b, out.TaskID, "one two\n")
}

// The check in front of the patterns must never say no to something they would take.
func TestTheQuickCheckMissesNothingThePatternsFind(t *testing.T) {
	seeds := []string{
		"sk-abcdefgh12345678", "ghp_0123456789abcdefghijklmnop", "gho_0123456789abcdefghijklmnop",
		"ghu_0123456789abcdefghijklmnop", "ghs_0123456789abcdefghijklmnop", "ghr_0123456789abcdefghijklmnop",
		"github_pat_0123456789abcdefghijklmnop", "glpat-0123456789abcdefgh", "AKIA0123456789ABCDEF", "ASIA0123456789ABCDEF",
		"xoxb-0123456789", "xoxp-0123456789", "AIza0123456789abcdefghijklmnopqrstuvwx", "npm_0123456789abcdefghijklmnopqrstuvwx",
		"eyJabcdefgh.abcdefgh.abcdefgh",
		"Bearer abcdefghijklmnopqrstuvwxyz", "BASIC abcdefghijklmnopqrstuvwxyz", "bAsIc abcdefghijklmnopqrstuvwxyz",
		"baſic abcdefghijklmnopqrstuvwxyz",
		"password=abcdefgh", "PASSWD: abcdefgh", "paſſword=abcdefgh", "my_SECRET_x='abcdefgh'", "ſecret=abcdefgh",
		"api_key=abcdefgh", "API-KEY=abcdefgh", "apikey: abcdefgh", "apiKey=abcdefgh", "api_Key=abcdefgh",
		"access_key=abcdefgh", "Access-Key=abcdefgh", "accesskey=abcdefgh", "acceſſkey=abcdefgh", "accessKey=abcdefgh",
		"token=abcdefgh", "TOKEN: abcdefgh", "toKen=abcdefgh", "\"auth_token\": \"abcdefgh\"",
		"https://me:abcdefgh@example.test", "postgres://me:p@example.test",
	}
	r := newRedactor(nil)
	for _, seed := range seeds {
		for _, line := range []string{seed, "x " + seed + " y\n", "\xff" + seed, strings.ToUpper(seed), strings.ToLower(seed)} {
			if r.patterns(line) == line {
				if line == seed {
					t.Errorf("%q isn't an example of anything", seed)
				}
				continue
			}
			if !mayHoldSecret(line) {
				t.Errorf("%q would get through", line)
			}
		}
	}
}

func BenchmarkRedactor(b *testing.B) {
	var lines []string
	size := 0
	for i := range 2000 {
		lines = append(lines, fmt.Sprintf("2026-11-02T10:00:%02d INFO server.go:%d handled request id=%d path=/api/v1/items status=200 dur=12ms\n", i%60, i, i))
		size += len(lines[i])
	}
	r := newRedactor(environSecrets())
	b.SetBytes(int64(size))
	for b.Loop() {
		for _, line := range lines {
			r.line(line)
		}
	}
}

func BenchmarkLoudForegroundCommand(b *testing.B) {
	b.SetBytes(64 << 20)
	for b.Loop() {
		c := newCapture(maxBashOutput, b.TempDir())
		c.redact = newRedactor(environSecrets())
		chunk := []byte(strings.Repeat("2026-11-02T10:00:00 INFO handled request id=1234 path=/api/v1/items\n", 32<<10/67))
		for sent := 0; sent < 64<<20; sent += len(chunk) {
			c.Write(chunk)
		}
		c.close()
	}
}
