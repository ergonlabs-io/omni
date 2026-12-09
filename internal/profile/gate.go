package profile

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// GateSpec is what an agent needs to put omni's taint gate in front of its tools.
type GateSpec struct {
	// URL is the launch process's gate endpoint, on 127.0.0.1.
	URL string
	// Origin is URL's scheme, host and port.
	Origin string
	// Self is omni's own executable, for an agent whose hook has to be a command.
	Self string
	// Args are what the person typed for the agent, verbatim.
	Args []string
	// Env is the environment the agent starts with.
	Env []string
	// Own are omni's other flags for this launch, which a preflight runs with so it
	// sees the agent as it will start.
	Own []string
}

// GateLaunch is how one launch carries the gate.
type GateLaunch struct {
	// Args go in front of the agent's arguments, with omni's other flags.
	Args []string
	// Preflight, if set, asks the agent itself whether the hook will run, before the
	// agent starts. It returns the arguments to launch with, which can differ from
	// Args, and what is worth warning about. An error refuses the launch.
	Preflight func(ctx context.Context, run PreflightRun) (args []string, warnings []string, err error)
}

// PreflightRun is the agent as the launch would run it.
type PreflightRun struct {
	Binary string
	Env    []string
	Dir    string
}

// Refused is a launch something of omni's can't be added to: What says which (the
// gate, the bridge, the idle hooks), and Why what the person can drop or fix. Its text
// is said to the person.
type Refused struct{ What, Why string }

func (e *Refused) Error() string { return e.What + ": " + e.Why }

// What a Refused is about, as the person reads it.
const (
	refusedGate = "omni's taint gate can't be used"
	refusedSafe = "the bridge can't be used with this launch"
	refusedIdle = "omni can't tell when the agent is idle"
)

// SafeRefused is what callers outside profile match a bridge refusal by. Safe returns
// no other kind of Refused.
type SafeRefused = Refused

// refuse is a Gate refusal; the person can turn the bridge off for the project, or fix
// what it names.
func refuse(format string, args ...any) error {
	return &Refused{What: refusedGate, Why: fmt.Sprintf(format, args...)}
}

// JoinSettings makes one --settings out of every --settings=<json> in args, which
// are omni's own flags. Claude Code keeps only the last --settings it is given, so
// two of omni's would lose one. The joined flag goes where the first was.
func JoinSettings(args []string) ([]string, error) {
	var out []string
	merged := map[string]any{}
	at := -1
	for _, a := range args {
		v, ok := strings.CutPrefix(a, "--settings=")
		if !ok {
			out = append(out, a)
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(v), &m); err != nil {
			return nil, fmt.Errorf("omni's own --settings isn't a JSON object: %w", err)
		}
		mergeInto(merged, m)
		if at < 0 {
			at = len(out)
			out = append(out, "")
		}
	}
	if at < 0 {
		return args, nil
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	out[at] = "--settings=" + string(data)
	return out, nil
}

// mergeInto adds src to dst: objects merge key by key, lists join, and anything
// else in src replaces what dst had.
func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		switch v := v.(type) {
		case map[string]any:
			if d, ok := dst[k].(map[string]any); ok {
				mergeInto(d, v)
				continue
			}
		case []any:
			if d, ok := dst[k].([]any); ok {
				dst[k] = append(d, v...)
				continue
			}
		}
		dst[k] = v
	}
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// typed walks an agent's arguments for a flag, in --flag value, --flag=value and,
// when short isn't empty, -xvalue form, calling fn with each value.
func typed(args []string, long, short string, fn func(value string)) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == long || (short != "" && a == short):
			if i+1 < len(args) {
				i++
				fn(args[i])
			} else {
				fn("")
			}
		case strings.HasPrefix(a, long+"="):
			fn(a[len(long)+1:])
		case short != "" && len(a) > 2 && strings.HasPrefix(a, short) && !strings.HasPrefix(a, "--"):
			fn(strings.TrimPrefix(a[2:], "="))
		}
	}
}
