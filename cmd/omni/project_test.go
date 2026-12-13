package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// confirmingDaemon refuses a loosening until it comes back with confirm.
type confirmingDaemon struct{ calls []string }

func (d *confirmingDaemon) call(_ context.Context, method string, params, out any) error {
	data, _ := json.Marshal(params)
	d.calls = append(d.calls, method+" "+string(data))
	if !strings.Contains(string(data), `"confirm":true`) {
		return api.ConfirmationRequired([]config.Loosening{{Path: "bridge", From: "false", To: "true"}})
	}
	raw, _ := json.Marshal(api.ProjectConfigWriteResult{Loosened: []config.Loosening{{Path: "bridge", From: "false", To: "true"}}, Note: api.AppliesNote})
	return json.Unmarshal(raw, out)
}

func projectCmd(term *keyTermFake, d keyCaller, f projectFlags) (projectConfig, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return projectConfig{d: d, out: &out, errOut: &errOut, in: term, flags: f, ref: api.ProjectConfigRef{Path: "/work"}}, &out, &errOut
}

func TestProjectConfigAsksBeforeLoosening(t *testing.T) {
	t.Parallel()
	set := api.ProjectConfigSetParams{ProjectConfigRef: api.ProjectConfigRef{Path: "/work"}, Key: "bridge", Value: "true"}

	// No terminal and no --yes: nothing changes.
	d := &confirmingDaemon{}
	pc, _, errOut := projectCmd(&keyTermFake{}, d, projectFlags{})
	if code := pc.write(context.Background(), "project.config.set", set, "set bridge"); code != exitUsage || len(d.calls) != 1 {
		t.Fatalf("exit %d, calls %v", code, d.calls)
	}
	if !strings.Contains(errOut.String(), "--yes") || !strings.Contains(errOut.String(), "bridge: false → true") {
		t.Errorf("stderr = %q", errOut)
	}

	// A person says no at a terminal.
	d = &confirmingDaemon{}
	pc, _, _ = projectCmd(&keyTermFake{terminal: true, lines: []string{"n"}}, d, projectFlags{})
	if code := pc.write(context.Background(), "project.config.set", set, "set bridge"); code != exitUsage || len(d.calls) != 1 {
		t.Fatalf("exit %d, calls %v", code, d.calls)
	}

	// And yes.
	d = &confirmingDaemon{}
	pc, out, _ := projectCmd(&keyTermFake{terminal: true, lines: []string{"y"}}, d, projectFlags{})
	if code := pc.write(context.Background(), "project.config.set", set, "set bridge"); code != exitOK || len(d.calls) != 2 {
		t.Fatalf("exit %d, calls %v", code, d.calls)
	}
	if !strings.Contains(out.String(), "loosened, and logged") || !strings.Contains(out.String(), "relaunched") {
		t.Errorf("stdout = %q", out)
	}

	// --yes asks nothing.
	d = &confirmingDaemon{}
	pc, _, _ = projectCmd(&keyTermFake{}, d, projectFlags{yes: true})
	if code := pc.write(context.Background(), "project.config.set", set, "set bridge"); code != exitOK {
		t.Fatalf("exit %d", code)
	}
}

func TestParseProjectFlags(t *testing.T) {
	t.Parallel()
	f, err := parseProjectFlags([]string{"config", "set", "--project", "shop", "native.model", "m", "--yes"})
	if err != nil || f.project != "shop" || !f.yes || strings.Join(f.words, " ") != "config set native.model m" {
		t.Fatalf("%+v %v", f, err)
	}
	// A value can start with a dash.
	f, err = parseProjectFlags([]string{"config", "set", "budget.x", "-1"})
	if err != nil || len(f.words) != 4 {
		t.Fatalf("%+v %v", f, err)
	}
	if _, err := parseProjectFlags([]string{"--bogus"}); err == nil {
		t.Error("took an unknown flag")
	}
}
