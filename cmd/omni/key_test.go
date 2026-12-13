package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// A fake key only. It's split so that a search doesn't find it whole.
const cliKey = "sk-ant-api03-" + "FAKE-cli-key-3b9d"

type keyTermFake struct {
	terminal bool
	secret   string
	lines    []string
	prompts  []string
}

func (f *keyTermFake) IsTerminal() bool { return f.terminal }

func (f *keyTermFake) Secret(prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	return f.secret, nil
}

func (f *keyTermFake) Line(prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if len(f.lines) == 0 {
		return "", errors.New("no more input")
	}
	line := f.lines[0]
	f.lines = f.lines[1:]
	return line, nil
}

type sentCall struct {
	method string
	params string
}

type keyDaemon struct {
	calls   []sentCall
	answers map[string]any
}

func (f *keyDaemon) call(_ context.Context, method string, params, out any) error {
	data, _ := json.Marshal(params)
	f.calls = append(f.calls, sentCall{method, string(data)})
	if a, ok := f.answers[method]; ok {
		raw, _ := json.Marshal(a)
		return json.Unmarshal(raw, out)
	}
	return nil
}

func keyCmd(term *keyTermFake, d *keyDaemon, flags keyFlags) (keyCommand, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return keyCommand{d: d, t: term, out: &out, errOut: &errOut, wd: "/work/repo", flags: flags}, &out, &errOut
}

func TestKeyAddNeedsATerminal(t *testing.T) {
	t.Parallel()
	d := &keyDaemon{}
	k, _, errOut := keyCmd(&keyTermFake{terminal: false, secret: cliKey}, d, keyFlags{})
	if code := k.add(context.Background(), "anthropic"); code != exitUsage {
		t.Fatalf("exit %d", code)
	}
	if len(d.calls) != 0 || !strings.Contains(errOut.String(), "terminal") {
		t.Fatalf("%v %q", d.calls, errOut)
	}
}

func TestKeyAddDefaultsToThisProjectAndOffersACap(t *testing.T) {
	t.Parallel()
	d := &keyDaemon{answers: map[string]any{
		"key.add": api.KeyAddResult{
			Key:    api.ProviderKey{Provider: "anthropic", Added: true, Projects: []api.KeyProject{{ID: "prj_1", Name: "repo"}}},
			First:  true,
			Budget: api.BudgetCaps{Lines: []string{"No spend cap is set."}},
		},
		"budget.setDayCap": api.BudgetCaps{Limits: api.BudgetLimits{DayDollars: 7.5}},
	}}
	term := &keyTermFake{terminal: true, secret: " " + cliKey + "\n", lines: []string{"", "7.50"}}
	k, out, errOut := keyCmd(term, d, keyFlags{})
	if code := k.add(context.Background(), "anthropic"); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if len(d.calls) != 3 || d.calls[0].method != "key.add" || d.calls[1].method != "key.list" || d.calls[2].method != "budget.setDayCap" {
		t.Fatalf("%v", d.calls)
	}
	var sent api.KeyAddParams
	json.Unmarshal([]byte(d.calls[0].params), &sent)
	if sent.Key != cliKey || sent.Here != "/work/repo" || sent.AllProjects || sent.Provider != "anthropic" {
		t.Fatalf("%+v", sent)
	}
	if !strings.Contains(d.calls[2].params, "7.5") {
		t.Fatalf("%v", d.calls[1])
	}
	shown := out.String() + errOut.String() + strings.Join(term.prompts, "")
	if strings.Contains(shown, cliKey) {
		t.Fatal("the key was shown")
	}
	if !strings.Contains(out.String(), "[budget]") || !strings.Contains(out.String(), "repo") {
		t.Fatalf("%s", out)
	}
}

func TestKeyAddForEveryProjectAsksNothingAboutProjects(t *testing.T) {
	t.Parallel()
	d := &keyDaemon{answers: map[string]any{"key.add": api.KeyAddResult{Key: api.ProviderKey{Provider: "openai", Added: true, AllProjects: true}}}}
	term := &keyTermFake{terminal: true, secret: "sk-proj-FAKE-0001"}
	k, _, _ := keyCmd(term, d, keyFlags{all: true})
	if code := k.add(context.Background(), "openai"); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	if len(term.prompts) != 1 || !strings.Contains(d.calls[0].params, `"allProjects":true`) || strings.Contains(d.calls[0].params, "here") {
		t.Fatalf("%v %v", term.prompts, d.calls)
	}
}

func TestKeyEnableAndDisableKeepTheOtherProjects(t *testing.T) {
	t.Parallel()
	listed := api.KeyListResult{Keys: []api.ProviderKey{{Provider: "anthropic", Added: true, Projects: []api.KeyProject{{ID: "prj_a"}, {ID: "prj_here"}}}}}
	d := &keyDaemon{answers: map[string]any{
		"key.list":        listed,
		"project.resolve": map[string]any{"project": map[string]any{"id": "prj_here", "name": "here"}},
		"key.scope":       api.ProviderKey{Provider: "anthropic", Added: true, Projects: []api.KeyProject{{ID: "prj_a"}}},
	}}
	k, _, _ := keyCmd(&keyTermFake{}, d, keyFlags{})
	if code := k.enable(context.Background(), "anthropic", false); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	last := d.calls[len(d.calls)-1]
	if last.method != "key.scope" || !strings.Contains(last.params, "prj_a") || strings.Contains(last.params, "prj_here") {
		t.Fatalf("%v", last)
	}
	d.calls = nil
	if code := k.enable(context.Background(), "anthropic", true); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	last = d.calls[len(d.calls)-1]
	if !strings.Contains(last.params, `"here":"/work/repo"`) || !strings.Contains(last.params, "prj_a") {
		t.Fatalf("%v", last)
	}
}

// A key typed where a provider or a command goes isn't echoed back, and nothing is
// read from a pipe: the process never reaches the daemon.
func TestTheKeyCommandNeverEchoesAKeyFromItsArguments(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	for _, args := range [][]string{
		{"key", "add", cliKey},
		{"key", cliKey},
		{"key", "remove", cliKey},
		{"key", "cap", cliKey},
	} {
		stdout, stderr, err := omni(t, env, args...)
		if err == nil {
			t.Fatalf("%v: accepted", args[:2])
		}
		if strings.Contains(stdout+stderr, cliKey) || strings.Contains(stdout+stderr, "FAKE") {
			t.Fatalf("%v: echoed: %s %s", args[:2], stdout, stderr)
		}
	}
	// stdin here is a pipe, not a terminal.
	_, stderr, err := omni(t, env, "key", "add", "anthropic")
	if exitCode(t, err) != exitUsage || !strings.Contains(stderr, "terminal") {
		t.Fatalf("%v: %s", err, stderr)
	}
}
