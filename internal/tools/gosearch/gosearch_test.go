package gosearch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// search runs from the arguments the tool passes, with the pattern and paths added.
func search(t *testing.T, flags []string, pattern string, paths ...string) (stdout, stderr string, code int) {
	t.Helper()
	args := append([]string{"--no-config", "--color=never", "--null", "--sort=path", "--max-columns=1000"}, flags...)
	args = append(args, "--regexp="+pattern, "--")
	var out, errs bytes.Buffer
	code = Run(append(args, paths...), &out, &errs)
	return out.String(), errs.String(), code
}

func TestGitignoreCountsOnlyInARepository(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".gitignore", "a.txt\n")
	write(t, dir, "a.txt", "needle\n")
	write(t, dir, "b.txt", "needle\n")
	out, _, _ := search(t, nil, "needle", dir)
	if want := dir + "/a.txt\x001:needle\n" + dir + "/b.txt\x001:needle\n"; out != want {
		t.Errorf("outside a repository: %q", out)
	}
	write(t, dir, ".git/HEAD", "ref\n")
	out, _, _ = search(t, nil, "needle", dir)
	if want := dir + "/b.txt\x001:needle\n"; out != want {
		t.Errorf("inside one: %q", out)
	}
}

func TestParentIgnoreFilesApply(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".git/HEAD", "ref\n")
	write(t, dir, ".gitignore", "skip.txt\n")
	write(t, dir, "sub/skip.txt", "needle\n")
	write(t, dir, "sub/see.txt", "needle\n")
	out, _, _ := search(t, nil, "needle", filepath.Join(dir, "sub"))
	if strings.Contains(out, "skip.txt") || !strings.Contains(out, "see.txt") {
		t.Errorf("%q", out)
	}
}

func TestNamedFileIsSearchedWhateverIsIgnored(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".ignore", ".hidden\n")
	write(t, dir, ".hidden", "needle\n")
	out, _, code := search(t, nil, "needle", filepath.Join(dir, ".hidden"))
	if code != 0 || !strings.Contains(out, "1:needle") {
		t.Errorf("exit %d: %q", code, out)
	}
}

func TestBinaryFilesAreLeftAlone(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "bin", "\x00needle\n")
	write(t, dir, "txt", "needle\n")
	out, _, _ := search(t, nil, "needle", dir)
	if strings.Contains(out, "bin") {
		t.Errorf("%q", out)
	}
}

func TestMatchesSurviveAMissingPath(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.txt", "needle\n")
	out, errs, code := search(t, nil, "needle", filepath.Join(dir, "a.txt"), filepath.Join(dir, "nope"))
	if code != 2 || !strings.Contains(out, "needle") || !strings.Contains(errs, "nope") {
		t.Errorf("exit %d, %q, %q", code, out, errs)
	}
}

func TestExitCodes(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.txt", "hay\n")
	if _, _, code := search(t, nil, "needle", dir); code != 1 {
		t.Errorf("no match: exit %d", code)
	}
	if _, errs, code := search(t, nil, "(", dir); code != 2 || !strings.Contains(errs, "regex parse error") {
		t.Errorf("bad regex: exit %d, %q", code, errs)
	}
}

func TestUnknownFlagIsAnError(t *testing.T) {
	var out, errs bytes.Buffer
	if code := Run([]string{"--pre=evil", "--regexp=x", "--", "."}, &out, &errs); code != 2 || !strings.Contains(errs.String(), "--pre") {
		t.Errorf("exit %d, %q", code, errs.String())
	}
}

func TestConfigFromTheEnvironmentIsNotRead(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.txt", "NEEDLE\n")
	conf := filepath.Join(t.TempDir(), "rc")
	if err := os.WriteFile(conf, []byte("--ignore-case\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RIPGREP_CONFIG_PATH", conf)
	if _, _, code := search(t, nil, "needle", dir); code != 1 {
		t.Errorf("exit %d", code)
	}
}
