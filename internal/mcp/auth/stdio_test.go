package auth_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/mcp/auth/authtest"
)

const stdioSecret = "planted-stdio-value-41c9"

var vault = auth.Command{Project: "prj_one", Argv: []string{"/usr/local/bin/vault-mcp", "--stdio"}}

func TestAStdioSecretIsBoundToOneCommandInOneProject(t *testing.T) {
	var seen []string
	k := authtest.NewKeychain()
	m := auth.New(auth.Options{Keychain: k, Seen: func(v string) { seen = append(seen, v) }})
	bound, err := m.SetEnv(vault, "vault", "VAULT_TOKEN", "  "+stdioSecret+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if bound.Server != "vault" || len(bound.Names) != 1 || bound.Names[0] != "VAULT_TOKEN" || len(bound.ID) != 12 {
		t.Fatalf("bound %+v", bound)
	}
	got := m.Env(vault)
	if len(got) != 1 || got[0].Name != "VAULT_TOKEN" || got[0].Value.Reveal() != stdioSecret {
		t.Fatalf("got %+v", got)
	}
	if len(seen) == 0 || seen[0] != stdioSecret {
		t.Fatalf("redaction wasn't told: %q", seen)
	}

	// It survives a restart, through the keychain.
	again := auth.New(auth.Options{Keychain: k})
	if got := again.Env(vault); len(got) != 1 || got[0].Value.Reveal() != stdioSecret {
		t.Fatalf("after a restart: %+v", got)
	}

	// Anything else gets nothing.
	for _, other := range []auth.Command{
		{Project: "prj_two", Argv: vault.Argv},
		{Project: "", Argv: vault.Argv},
		{Project: vault.Project, Argv: []string{"/usr/local/bin/vault-mcp"}},
		{Project: vault.Project, Argv: []string{"/usr/local/bin/vault-mcp", "--stdio", "--debug"}},
		{Project: vault.Project, Argv: []string{"/usr/bin/env", "MODE=x", "/usr/local/bin/vault-mcp", "--stdio"}},
		{Project: vault.Project, Argv: []string{"/tmp/vault-mcp", "--stdio"}},
		// The words joined differently are a different command.
		{Project: vault.Project, Argv: []string{"/usr/local/bin/vault-mcp --stdio"}},
	} {
		if got := again.Env(other); len(got) != 0 {
			t.Errorf("%+v got %+v", other, got)
		}
	}
}

func TestAStdioSecretIsBoundToTheFolderItsServerStartsIn(t *testing.T) {
	k := authtest.NewKeychain()
	m := auth.New(auth.Options{Keychain: k})

	// One bound before folders counted still matches the same command with none.
	if _, err := m.SetEnv(vault, "vault", "VAULT_TOKEN", stdioSecret); err != nil {
		t.Fatal(err)
	}
	inTools := vault
	inTools.Dir = "/work/tools"
	if got := m.Env(inTools); len(got) != 0 {
		t.Fatalf("a command started in a folder got the secret bound without one: %+v", got)
	}

	relative := auth.Command{Project: vault.Project, Argv: []string{"./vault-mcp"}, Dir: "/work/tools"}
	if _, err := m.SetEnv(relative, "vault", "VAULT_TOKEN", stdioSecret); err != nil {
		t.Fatal(err)
	}
	if got := auth.New(auth.Options{Keychain: k}).Env(relative); len(got) != 1 {
		t.Fatalf("after a restart: %+v", got)
	}
	for _, other := range []auth.Command{
		{Project: vault.Project, Argv: relative.Argv},
		{Project: vault.Project, Argv: relative.Argv, Dir: "/work/elsewhere"},
	} {
		if got := m.Env(other); len(got) != 0 {
			t.Errorf("%+v got %+v", other, got)
		}
	}
}

func TestOnlyACredentialsNameCarriesAStdioSecret(t *testing.T) {
	m := auth.New(auth.Options{Keychain: authtest.NewKeychain()})
	for _, name := range []string{
		"PATH", "HOME", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "BASH_ENV", "ENV", "IFS", "PS4",
		"NODE_OPTIONS", "PYTHONSTARTUP", "OMNI_SANDBOX", "TMPDIR", "MODE", "GIT_ASKPASS",
		"LD_TOKEN", "OMNI_TOKEN", "NODE_AUTH_TOKEN", "a b", "1TOKEN", "TOKEN=x", "",
		// A provider's, by name.
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY",
		"AZURE_OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY", "XAI_API_KEY", "AWS_SECRET_ACCESS_KEY",
		"AWS_BEARER_TOKEN_BEDROCK", "OPENROUTER_API_KEY",
	} {
		if _, err := m.SetEnv(vault, "vault", name, stdioSecret); err == nil {
			t.Errorf("%q was bound", name)
		}
	}
	for _, name := range []string{"VAULT_TOKEN", "GITHUB_PERSONAL_ACCESS_TOKEN", "SLACK_BOT_TOKEN", "BRAVE_API_KEY", "DB_PASSWORD", "GITHUB_PAT", "LINEAR_AUTH"} {
		if _, err := m.SetEnv(vault, "vault", name, stdioSecret); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAStdioSecretHasToBeOneThatCanBeFound(t *testing.T) {
	m := auth.New(auth.Options{Keychain: authtest.NewKeychain(), KnownKeys: func() []string { return []string{"held-provider-key-1234"} }})
	for _, value := range []string{
		"q7z1", "has a space", "two\nlines", "tab\there", `quote"d-value`, `back\slash-value`, "angle<value>", "amp&value-1",
		strings.Repeat("x", 17<<10),
		// Providers', by shape or because this machine holds it.
		"sk-ant-api03-abcdefghijklmnop", "sk-proj-abcdefghijklmnop", "held-provider-key-1234",
	} {
		_, err := m.SetEnv(vault, "vault", "VAULT_TOKEN", value)
		if err == nil {
			t.Errorf("%.30q was bound", value)
			continue
		}
		if len(value) > 4 && strings.Contains(err.Error(), value) {
			t.Errorf("the refusal quotes the value: %v", err)
		}
	}
	if got := m.Env(vault); len(got) != 0 {
		t.Fatalf("something was bound: %+v", got)
	}
}

func TestNoAnswerAboutAStdioSecretHoldsIt(t *testing.T) {
	k := authtest.NewKeychain()
	m := auth.New(auth.Options{Keychain: k})
	bound, err := m.SetEnv(vault, "vault", "VAULT_TOKEN", stdioSecret)
	if err != nil {
		t.Fatal(err)
	}
	list, err := m.ListEnv()
	if err != nil {
		t.Fatal(err)
	}
	about, _ := m.EnvFor(vault)
	env := m.Env(vault)
	var all strings.Builder
	for _, v := range []any{bound, list, about, env, m} {
		data, _ := json.Marshal(v)
		fmt.Fprintf(&all, "%s %+v %#v %v\n", data, v, v, v)
	}
	if strings.Contains(all.String(), stdioSecret) {
		t.Fatalf("an answer holds the secret:\n%s", all.String())
	}
	if len(list) != 1 || list[0].ID != bound.ID || strings.Join(list[0].Command, " ") != "/usr/local/bin/vault-mcp --stdio" {
		t.Fatalf("list %+v", list)
	}
	// The keychain is where it is.
	if len(k.Items) == 0 {
		t.Fatal("nothing in the keychain")
	}
}

func TestAStdioSecretCanBeForgotten(t *testing.T) {
	k := authtest.NewKeychain()
	m := auth.New(auth.Options{Keychain: k})
	bound, err := m.SetEnv(vault, "vault", "VAULT_TOKEN", stdioSecret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetEnv(vault, "vault", "VAULT_PASSWORD", stdioSecret+"-2"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "abc", "zzzzzzzzzzzz"} {
		if err := m.UnsetEnv(id, ""); err == nil {
			t.Errorf("%q forgot something", id)
		}
	}
	if err := m.UnsetEnv(bound.ID, "OTHER_TOKEN"); err == nil {
		t.Error("a name that isn't bound was forgotten")
	}
	if err := m.UnsetEnv(bound.ID, "VAULT_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if got := m.Env(vault); len(got) != 1 || got[0].Name != "VAULT_PASSWORD" {
		t.Fatalf("got %+v", got)
	}
	if err := m.UnsetEnv(bound.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := auth.New(auth.Options{Keychain: k}).Env(vault); len(got) != 0 {
		t.Fatalf("still bound after a restart: %+v", got)
	}
	if len(k.Items) != 0 {
		t.Fatalf("the keychain still has %d items", len(k.Items))
	}
}

func TestAStdioSecretIsntKeptWhenTheKeychainWont(t *testing.T) {
	k := authtest.NewKeychain()
	k.Broken = true
	m := auth.New(auth.Options{Keychain: k})
	if _, err := m.SetEnv(vault, "vault", "VAULT_TOKEN", stdioSecret); err == nil || strings.Contains(err.Error(), stdioSecret) {
		t.Fatalf("err %v", err)
	}
	if got := m.Env(vault); len(got) != 0 {
		t.Fatalf("held in memory only: %+v", got)
	}
	if _, err := m.ListEnv(); err == nil {
		t.Fatal("a keychain that can't be read listed nothing as if it were empty")
	}
}

// TestHTTPBindingsSurviveStdioOnes: both are kept in one record.
func TestHTTPBindingsSurviveStdioOnes(t *testing.T) {
	k := authtest.NewKeychain()
	m := auth.New(auth.Options{Keychain: k})
	if err := m.SetToken("https://mcp.example.com/mcp", "a-static-token-123"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetEnv(vault, "vault", "VAULT_TOKEN", stdioSecret); err != nil {
		t.Fatal(err)
	}
	again := auth.New(auth.Options{Keychain: k})
	servers, err := again.List()
	if err != nil || len(servers) != 1 {
		t.Fatalf("%v %+v", err, servers)
	}
	if got := again.Env(vault); len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
}
