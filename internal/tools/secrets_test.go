//go:build unix

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeValue has no credential's shape, so only knowing it can catch it.
const fakeValue = "plain-fake-value-7c1e"

func knowing(values ...string) *Secrets {
	s := NewSecrets(nil)
	s.Add(values...)
	return s
}

func TestOnlyCredentialNamesCount(t *testing.T) {
	const value = "some-value-long-enough"
	for name, want := range map[string]bool{
		"GIT_AUTHOR_NAME": false, "GIT_AUTHOR_EMAIL": false, "GIT_AUTHOR_DATE": false, "SSH_AUTH_SOCK": false,
		"XAUTHORITY": false, "KUBE_TOKEN_PATH": false, "SOME_KEY_FILE": false,
		"AUTH": true, "BASIC_AUTH": true, "AUTH_HEADER": true, "OAUTH_CLIENT": true, "HTTP_AUTHORIZATION": true,
		"GITHUB_TOKEN": true, "ANTHROPIC_API_KEY": true, "DB_PASSWORD": true, "AWS_SECRET_ACCESS_KEY": true,
	} {
		got := NewSecrets([]string{name + "=" + value}).replace(value) != value
		if got != want {
			t.Errorf("%s counts: %v", name, got)
		}
	}
}

func TestCodeIsNotASecret(t *testing.T) {
	r := newRedactor(nil)
	for _, line := range []string{
		`token := req.Header.Get("x")`,
		`token = something()`,
		`secret: makeSecret(a, b)`,
		`password: Optional[str] = None`,
		`token_ttl = 86400000`,
		`token = cfg.AuthToken`,
		`apiKey: this.config.apiKey`,
		`$token = $this->getAccessToken()`,
		`client(api_key=api_key)`,
		`client(password=password, timeout=3)`,
		`client(api_key=credentials)`,
		`password=${DB_PASSWORD}`,
		`password: {{ vault_password }}`,
		`password=$DB_PASSWORD`,
	} {
		if got := r.line(line); got != line {
			t.Errorf("%q became %q", line, got)
		}
	}
}

func TestWhatLooksLikeCodeIsStillASecretWhenItCanBeOne(t *testing.T) {
	r := newRedactor(nil)
	for _, line := range []string{
		`password=hunter2hunter2`,
		`password = correcthorsebattery`,
		`token="getToken()"`,
		`password: 'cfg.Password'`,
		`token=sess1abc.q2w3e4r5.y7u8i9o0`,
		`secret=Pa55w0rd(x)`,
		`api_key: abcdefgh12345678`,
		`connect(password=dbPassword, host=h)`, // a variable, but no more than a password is
	} {
		if got := r.line(line); !strings.Contains(got, redacted) {
			t.Errorf("%q came through", line)
		}
	}
}

func TestAKeyAddedLaterReachesARunningRedactor(t *testing.T) {
	s := NewSecrets(nil)
	r := s.output()
	if got := r.line("key " + fakeValue); strings.Contains(got, redacted) {
		t.Fatalf("too soon: %q", got)
	}
	s.Add(fakeValue)
	if got := r.line("key " + fakeValue); got != "key "+redacted {
		t.Fatal(got)
	}
}

func TestSecretsKeepWhatMatters(t *testing.T) {
	s := NewSecrets([]string{"A_TOKEN=fixed-value-1"})
	s.Add("short")
	if s.replace("short") != "short" {
		t.Error("a short value counted")
	}
	s.Add("first-rotated-key")
	for i := range maxRotatedValues {
		s.Add("first-rotated-key") // still in use
		s.Add(fmt.Sprintf("rotated-key-%d", i))
	}
	if s.replace("first-rotated-key fixed-value-1") != redacted+" "+redacted {
		t.Error("lost a value that is still in use")
	}
	if s.replace("rotated-key-0") == redacted {
		t.Error("kept every value for ever")
	}
	if len(s.rotated) > maxRotatedValues {
		t.Errorf("%d values", len(s.rotated))
	}
}

func TestValuesAreFoundInsideJSON(t *testing.T) {
	const value = `pass"word&with<odd>\chars`
	s := knowing(value)
	data, err := json.Marshal("x " + value + " y")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.replace(string(data)); got != `"x `+redacted+` y"` {
		t.Fatal(got)
	}
}

func TestDropPartial(t *testing.T) {
	s := knowing(fakeValue)
	for text, want := range map[string]string{
		"xx " + fakeValue[:6]: "xx ",
		"xx " + fakeValue[:3]: "xx " + fakeValue[:3],
		"nothing here":        "nothing here",
	} {
		if got := s.dropPartial(text); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestSecretFile(t *testing.T) {
	for name, want := range map[string]bool{
		".env": true, ".env.local": true, "prod.env": true, "a/b/.ENV": true, "server.pem": true, "tls.key": true,
		"credentials": true, "secrets.yaml": true, "prod.tfvars": true,
		"main.go": false, "env.go": false, "environment.ts": false, "keys.py": false, "secrets.go": false,
	} {
		if got := secretFile(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestReadHidesKnownValuesAndLeavesCode(t *testing.T) {
	env, _ := newEnv(t)
	env.Secrets = knowing(fakeValue)
	writeFile(t, env.Workspace, "a.go", "token = \"abcdefghijkl\"\nauth := Basic YWJjZGVmZ2hpamtsbW5vcHFy\nk := \""+fakeValue+"\"\nv := \"sk-abcdefghijklmnop\"\n")
	out, _ := runRead(t, env, readInput{Path: "a.go"})
	for _, want := range []string{`token = "abcdefghijkl"`, "Basic YWJjZGVmZ2hpamtsbW5vcHFy", `k := "` + redacted + `"`, `v := "` + redacted + `"`} {
		if !strings.Contains(out.Content, want) {
			t.Errorf("no %q in %q", want, out.Content)
		}
	}
	if strings.Contains(out.Content, fakeValue) {
		t.Error("the value came through")
	}
	if !strings.Contains(out.Note, RedactedNote) {
		t.Errorf("note: %q", out.Note)
	}
}

func TestReadSaysNothingWhenNothingWasHidden(t *testing.T) {
	env, _ := newEnv(t)
	env.Secrets = knowing(fakeValue)
	writeFile(t, env.Workspace, "a.go", "x := 1\n")
	if out, _ := runRead(t, env, readInput{Path: "a.go"}); out.Note != "" {
		t.Fatalf("note: %q", out.Note)
	}
}

func TestReadOfASecretFileGetsEveryPattern(t *testing.T) {
	env, _ := newEnv(t)
	env.Secrets = knowing()
	writeFile(t, env.Workspace, ".env", "OTHER_PASSWORD=not-known-to-omni\nNAME=app\n")
	out, _ := runRead(t, env, readInput{Path: ".env"})
	if strings.Contains(out.Content, "not-known-to-omni") || !strings.Contains(out.Content, "NAME=app") {
		t.Fatal(out.Content)
	}
}

// A link gives a file a second name; either one being a secrets file's is enough.
func TestReadOfASecretFileByAnotherNameGetsEveryPattern(t *testing.T) {
	env, _ := newEnv(t)
	env.Secrets = knowing()
	writeFile(t, env.Workspace, ".env", "OTHER_PASSWORD=not-known-to-omni\n")
	writeFile(t, env.Workspace, "plain.txt", "OTHER_PASSWORD=also-not-known\n")
	for link, target := range map[string]string{"notes.txt": ".env", ".env.local": "plain.txt"} {
		if err := os.Symlink(target, filepath.Join(env.Workspace, link)); err != nil {
			t.Fatal(err)
		}
		out, res := runRead(t, env, readInput{Path: link})
		if res.IsError || strings.Contains(out.Content, "not-known") {
			t.Fatalf("%s -> %s: %q", link, target, out.Content)
		}
	}
}

func TestReadHidesAPrivateKeyFromAnyOffset(t *testing.T) {
	env, _ := newEnv(t)
	env.Secrets = knowing()
	writeFile(t, env.Workspace, "fixture.txt", "before\n-----BEGIN PRIVATE KEY-----\nMIIfakebodyone\nMIIfakebodytwo\n-----END PRIVATE KEY-----\nafter\n")
	whole, _ := runRead(t, env, readInput{Path: "fixture.txt"})
	want := "1\tbefore\n2\t" + redacted + " a private key\n3\t" + redacted + "\n4\t" + redacted + "\n5\t" + redacted + "\n6\tafter\n"
	if whole.Content != want {
		t.Fatalf("%q", whole.Content)
	}
	page, _ := runRead(t, env, readInput{Path: "fixture.txt", Offset: 4, Limit: 3})
	if strings.Contains(page.Content, "MII") || !strings.Contains(page.Content, "6\tafter") {
		t.Fatalf("%q", page.Content)
	}
}

func TestReadLeavesNoPartOfAValueAtACut(t *testing.T) {
	env, _ := newEnv(t)
	env.Secrets = knowing(fakeValue)
	writeFile(t, env.Workspace, "long.txt", strings.Repeat("x", maxReadLineBytes-8)+fakeValue+strings.Repeat("y", 100)+"\n")
	out, _ := runRead(t, env, readInput{Path: "long.txt"})
	if strings.Contains(out.Content, fakeValue[:8]) {
		t.Fatal("part of the value came through")
	}
	if !strings.Contains(out.Content, "line cut") {
		t.Fatal(out.Content)
	}
}

func TestReadLabelsALineItself(t *testing.T) {
	env, _ := newEnv(t)
	env.Secrets = knowing(fakeValue)
	writeFile(t, env.Workspace, "a.txt", fakeValue+"\n")
	var labelled string
	label := func(_ int, line []byte) string { labelled = string(line); return "L|" }
	res, err := Read{Label: label}.Run(context.Background(), newCall(t, "read", readInput{Path: "a.txt"}), env)
	if err != nil {
		t.Fatal(err)
	}
	if labelled != fakeValue || strings.Contains(string(res.Output), fakeValue) || !strings.Contains(string(res.Output), "L|"+redacted) {
		t.Fatalf("%q %s", labelled, res.Output)
	}
}

func TestSearchIsRedacted(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	env.Secrets = knowing(fakeValue)
	writeFile(t, env.Workspace, "a.txt", "needle "+fakeValue+"\nneedle password=hunter2hunter2\nneedle plain\n")
	out, _ := runSearch(t, env, searchInput{Pattern: "needle", Context: 1})
	want := "a.txt:1:needle " + redacted + "\na.txt:2:needle password=" + redacted + "\na.txt:3:needle plain\n"
	if out.Matches != want {
		t.Fatalf("%q", out.Matches)
	}
	if !strings.Contains(out.Note, RedactedNote) {
		t.Fatalf("note: %q", out.Note)
	}
}

func TestSearchKeepsContextAndGroups(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	env.Secrets = knowing()
	writeFile(t, env.Workspace, "a.txt", "one\nneedle\ntwo\n\n\n\n\nneedle\n")
	out, _ := runSearch(t, env, searchInput{Pattern: "needle", Context: 1})
	want := "a.txt-1-one\na.txt:2:needle\na.txt-3-two\n--\na.txt-7-\na.txt:8:needle\n"
	if out.Matches != want {
		t.Fatalf("%q", out.Matches)
	}
	if out.Note != "" {
		t.Fatalf("note: %q", out.Note)
	}
}

func TestSearchKeepsAPrivateKeyToItsFile(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	env.Secrets = knowing()
	writeFile(t, env.Workspace, "a.pem", "-----BEGIN PRIVATE KEY-----\nMIIfakebody\n")
	writeFile(t, env.Workspace, "b.txt", "MIIfollows\n")
	out, _ := runSearch(t, env, searchInput{Pattern: "BEGIN|MII"})
	want := "a.pem:1:" + redacted + " a private key\na.pem:2:" + redacted + "\nb.txt:1:MIIfollows\n"
	if out.Matches != want {
		t.Fatalf("%q", out.Matches)
	}
}

func TestSearchLeavesNoPartOfAValueAtACut(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	env.Secrets = knowing(fakeValue)
	writeFile(t, env.Workspace, "a.txt", "needle "+strings.Repeat("x", maxSearchColumns-15)+fakeValue+strings.Repeat("y", 100)+"\n")
	out, _ := runSearch(t, env, searchInput{Pattern: "needle"})
	if strings.Contains(out.Matches, fakeValue[:8]) {
		t.Fatalf("%q", out.Matches)
	}
}

func TestClipRedactsTheResultAndTheFile(t *testing.T) {
	long := strings.Repeat("0123456789\n", 5000) + "last " + fakeValue + "\n"
	got, _, file, changed := Clip(long, t.TempDir(), knowing(fakeValue))
	if !changed || strings.Contains(got, fakeValue) {
		t.Fatal("came through in the result")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), fakeValue) {
		t.Fatal("came through in the file")
	}
}

func TestClipIsNeverRaw(t *testing.T) {
	t.Setenv("SOME_API_KEY", fakeValue)
	got, _, _, changed := Clip("a "+fakeValue+" b sk-abcdefghijklmnop", "", nil)
	if !changed || got != "a "+redacted+" b "+redacted {
		t.Fatal(got)
	}
}

func TestPatchKeepsItsShape(t *testing.T) {
	const patch = "@@ -1,1 +1,1 @@\n-old " + fakeValue + "\n+new token = \"abcdefghijkl\"\n"
	want := "@@ -1,1 +1,1 @@\n-old " + redacted + "\n+new token = \"abcdefghijkl\"\n"
	if got := knowing(fakeValue).Patch("a.go", patch); got != want {
		t.Fatalf("%q", got)
	}
	if got := knowing().Patch("a.go", ""); got != "" {
		t.Fatalf("%q", got)
	}
}
