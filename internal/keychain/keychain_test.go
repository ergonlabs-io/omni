package keychain_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/keychain"
)

var service = keychain.Service{Name: "omni-test-keys", Label: "omni test keys"}

const fakeValue = "sk-FAKE-value-that-must-not-leak"

func TestATestBinaryGetsNoKeychain(t *testing.T) {
	k := keychain.OS(service)
	if err := k.Put("x", fakeValue); !errors.Is(err, keychain.ErrNoKeychain) {
		t.Fatalf("%v", err)
	}
	if _, err := k.Get("x"); !errors.Is(err, keychain.ErrNoKeychain) {
		t.Fatalf("%v", err)
	}
}

// A tool that fails and prints what it was given: the value went in on stdin, never
// argv, and what the tool printed isn't in the error.
func TestAValueTravelsOnStdinAndNeverReachesAnError(t *testing.T) {
	dir := t.TempDir()
	args, stdin := filepath.Join(dir, "args"), filepath.Join(dir, "stdin")
	script := filepath.Join(dir, "tool")
	body := "#!/bin/sh\necho \"$@\" > " + args + "\ncat > " + stdin + "\ncat " + stdin + " >&2\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, k := range map[string]keychain.Keychain{
		"mac":            keychain.Mac(script, "", service),
		"secret service": keychain.SecretService(script, service),
	} {
		t.Run(name, func(t *testing.T) {
			err := k.Put("item", fakeValue)
			if err == nil || strings.Contains(err.Error(), fakeValue) || strings.Contains(err.Error(), "FAKE") {
				t.Fatalf("%v", err)
			}
			a, _ := os.ReadFile(args)
			in, _ := os.ReadFile(stdin)
			if strings.Contains(string(a), fakeValue) || !strings.Contains(string(a)+string(in), service.Name) {
				t.Fatalf("argv: %s", a)
			}
			if !strings.Contains(string(in), fakeValue) && !strings.Contains(string(in), "736b2d46414b45") {
				t.Fatalf("the value didn't go on stdin: %s", in)
			}
		})
	}
}

func TestFakeSecretServiceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "secret-tool")
	body := `#!/bin/sh
case "$1" in
store) file="` + dir + `/item-$6"; cat > "$file" ;;
lookup) file="` + dir + `/item-$5"; [ -f "$file" ] || exit 1; cat "$file" ;;
clear) file="` + dir + `/item-$5"; [ -f "$file" ] || exit 1; rm -f "$file" ;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	k := keychain.SecretService(script, service)
	if _, err := k.Get("x"); err != keychain.ErrNoItem {
		t.Fatalf("%v", err)
	}
	if err := k.Put("x", "value"); err != nil {
		t.Fatal(err)
	}
	if got, err := k.Get("x"); err != nil || got != "value" {
		t.Fatalf("%q, %v", got, err)
	}
	if err := k.Delete("x"); err != nil {
		t.Fatal(err)
	}
	if err := k.Delete("x"); err != keychain.ErrNoItem {
		t.Fatalf("%v", err)
	}
}
