package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// Made-up passwords for a generated file: no real credential.
const (
	unlockRight = "test-only-unlock-pw-4410"
	unlockWrong = "test-only-unlock-wrong-1"
)

type typedTerm struct {
	typed   []string
	prompts []string
}

func (f *typedTerm) IsTerminal() bool { return true }
func (f *typedTerm) Line(string) (string, error) {
	panic("unlock reads a password only without echo")
}

func (f *typedTerm) Secret(prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if len(f.typed) == 0 {
		return "", nil
	}
	s := f.typed[0]
	f.typed = f.typed[1:]
	return s, nil
}

// lockedDaemon waits on one PDF, which unlockRight opens.
type lockedDaemon struct{ given []string }

func (d *lockedDaemon) call(_ context.Context, method string, params, out any) error {
	switch method {
	case "document.passwordAsks":
		raw, _ := json.Marshal(api.DocumentAsksResult{Asks: []event.DocumentAsk{{Path: "/p/locked.pdf", Hash: "sha256:ab"}}})
		return json.Unmarshal(raw, out)
	case "document.password":
		p := params.(api.DocumentPasswordParams)
		d.given = append(d.given, p.Password)
		if p.Password != unlockRight {
			return &api.Error{Message: "That password didn't open locked.pdf. Check it and try again.", Data: api.ErrorData{Code: api.CodeWrongPassword}}
		}
	}
	return nil
}

func TestUnlockAsksAgainAfterAWrongPassword(t *testing.T) {
	t.Parallel()
	d := &lockedDaemon{}
	term := &typedTerm{typed: []string{unlockWrong, unlockRight}}
	var out, errOut bytes.Buffer
	if code := (unlockCommand{d: d, t: term, out: &out, errOut: &errOut}).run(context.Background(), "ses_1"); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if len(d.given) != 2 || len(term.prompts) != 2 || !strings.Contains(term.prompts[0], "/p/locked.pdf") {
		t.Fatalf("given %q, prompts %q", d.given, term.prompts)
	}
	if !strings.Contains(errOut.String(), "That password didn't open locked.pdf") || !strings.Contains(out.String(), "omni can open /p/locked.pdf now") {
		t.Fatalf("out %q, err %q", out.String(), errOut.String())
	}
	if all := out.String() + errOut.String() + strings.Join(term.prompts, ""); strings.Contains(all, unlockRight) || strings.Contains(all, unlockWrong) {
		t.Fatalf("a password was shown: %q", all)
	}
}

func TestUnlockSkipsOnAnEmptyLine(t *testing.T) {
	t.Parallel()
	d := &lockedDaemon{}
	var out bytes.Buffer
	if code := (unlockCommand{d: d, t: &typedTerm{}, out: &out, errOut: &out}).run(context.Background(), "ses_1"); code != exitOK || len(d.given) != 0 || !strings.Contains(out.String(), "Skipped") {
		t.Fatalf("exit %d, given %q: %s", code, d.given, out.String())
	}
}

func TestUnlockNeverTakesAPasswordAsAnArgument(t *testing.T) {
	t.Parallel()
	// The refusal's words are fixed, so nothing typed is quoted back.
	for _, args := range [][]string{{"ses_1", unlockRight}, {"--password=" + unlockRight, "ses_1"}} {
		if code := runUnlock(&Invocation{SubcommandArgs: args}); code != exitUsage {
			t.Fatalf("%q: exit %d", args, code)
		}
	}
}
