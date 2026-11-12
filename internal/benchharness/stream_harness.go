package benchharness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// streamRouterAddr is where StreamRouter listens in the container. omni.conf points
// the daemon at it, and it sends all but the CI peer's calls on to the relay.
const streamRouterAddr = "127.0.0.1:18090"

// StreamNative is omni's native loop driven by a message stream (L-15): the same
// daemon, sandbox and protocol as Native, with the task's stream.json delivered over
// time instead of one instruction. Arm is today or delegate. Scale runs the stream's
// clock faster for a scripted run; a real run uses 1.
type StreamNative struct {
	Native
	Arm   string
	Scale float64
}

// Name implements [Harness].
func (s StreamNative) Name() string { return "omni-stream-" + s.Arm }

// Version implements [Harness]. The scale is part of what is measured.
func (s StreamNative) Version() string {
	return s.Native.Version() + "+scale" + strconv.FormatFloat(s.scale(), 'g', -1, 64)
}

func (s StreamNative) scale() float64 {
	if s.Scale <= 0 {
		return 1
	}
	return s.Scale
}

// StreamPeerPolicy is the user policy of a stream run's own OMNI_HOME, in its
// container. omni's defaults let a session message only its parent and children, so
// the CI peer, which is neither, needs a rule to reach the main session through the
// inbox. It is the rule a person would add for a CI bot; it changes nothing in omni.
const StreamPeerPolicy = "peer * * allow\n"

// Start implements [Harness]. It is Native's, with the daemon's model calls going
// through the stream's router and StreamPeerPolicy as the home's user policy.
func (s StreamNative) Start(ctx context.Context, st *Stage) error {
	routed := *st
	routed.ModelURL = "http://" + streamRouterAddr
	if err := s.Native.Start(ctx, &routed); err != nil {
		return err
	}
	rules := filepath.Join(st.Scratch, "policy")
	if err := os.WriteFile(rules, []byte(StreamPeerPolicy), 0o644); err != nil {
		return err
	}
	return st.Engine.CopyIn(ctx, st.Container, rules, omniHome+"/policy")
}

// Run implements [Harness]. The driver gets the stream on stdin and prints its
// outcome, which becomes the run's agent detail.
func (s StreamNative) Run(ctx context.Context, st *Stage) (AgentEnd, error) {
	_, data, err := readStreamTask(st.Task)
	if err != nil {
		return AgentEnd{}, err
	}
	var out bytes.Buffer
	exit, err := st.Engine.Exec(ctx, st.Container, ExecSpec{
		Argv: []string{benchBin, "stream-drive", "--model", st.Model, "--arm", s.Arm,
			"--scale", strconv.FormatFloat(s.scale(), 'g', -1, 64), "--upstream", st.ModelURL, "--router", streamRouterAddr},
		Dir:    st.WorkDir,
		Env:    []string{"OMNI_HOME=" + omniHome},
		Stdin:  bytes.NewReader(data),
		Stdout: &out,
		Stderr: st.Log,
	})
	end := AgentEnd{Exit: exit}
	if err != nil {
		return end, err
	}
	var o StreamOutcome
	if json.Unmarshal(out.Bytes(), &o) == nil && o.Fixture != "" {
		end.Code = "stream " + o.Ended
		end.Detail = bytes.TrimSpace(out.Bytes())
	}
	return end, nil
}

// Residue implements [Harness]. The delegate arm's AGENTS.md is the harness's.
func (s StreamNative) Residue() []string {
	return append(s.Native.Residue(), filepath.Join(workDirOf(), "AGENTS.md"))
}

// workDirOf is where a stream task's image works: its WORKDIR.
func workDirOf() string { return "/app" }

// StreamArms are the harnesses for an arm list such as "today,delegate".
func StreamArms(arms string, commit string, scale float64) ([]Harness, error) {
	var hs []Harness
	for _, a := range strings.Split(arms, ",") {
		if a != ArmToday && a != ArmDelegate {
			return nil, fmt.Errorf("no stream arm %q: today or delegate", a)
		}
		hs = append(hs, StreamNative{Native: Native{Commit: commit}, Arm: a, Scale: scale})
	}
	return hs, nil
}

// WriteStreamTask writes a fixture where a stream task keeps it. It is how the
// committed stream.json files are made from BusyStream and QuietStream.
func WriteStreamTask(dir string, f StreamFixture) error {
	return os.WriteFile(filepath.Join(dir, "stream.json"), EncodeStream(f), 0o644)
}
