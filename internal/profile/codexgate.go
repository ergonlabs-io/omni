package profile

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// codexHookTimeout is the hook's timeout in seconds. The hook command answers by
	// gate.CommandDeadline, ahead of it, because a timeout lets the tool run.
	codexHookTimeout = 3600
	// codexHookKey is where Codex keeps the trust of the first handler of the first
	// PreToolUse group set with -c (SP-03).
	codexHookKey = "/<session-flags>/config.toml:pre_tool_use:0:0"
	// codexPreflightTimeout bounds the hooks/list check.
	codexPreflightTimeout = 30 * time.Second
)

// codexGate injects a PreToolUse command hook that matches every tool, with one -c,
// and trusts it in the same -c through hooks.state, which writes no file and needs no
// --dangerously-bypass-hook-trust (SP-03). features.hooks=true keeps a person's own
// setting from switching hooks off. The command is `omni gate <url>`, which turns
// anything but the gate's allow into a deny before the hook's timeout.
//
// Codex drops a hook it doesn't trust without a word and runs the tool, so the launch
// asks Codex itself, through app-server's hooks/list, before the agent starts: see
// codexPreflight.
func codexGate(spec GateSpec) (GateLaunch, error) {
	if err := codexArgsAllowGate(spec.Args); err != nil {
		return GateLaunch{}, err
	}
	if spec.Self == "" {
		return GateLaunch{}, refuse("omni couldn't find its own executable for Codex's hook")
	}
	command := shellQuote(spec.Self) + " gate " + shellQuote(spec.URL)
	hook := codexHook{command: command, hash: codexHookHash(command)}
	return GateLaunch{
		Args: hook.args(),
		Preflight: func(ctx context.Context, run PreflightRun) ([]string, []string, error) {
			return codexPreflight(ctx, run, hook, append(slices.Clone(spec.Own), codexUserConfig(spec.Args)...))
		},
	}, nil
}

type codexHook struct {
	command string
	hash    string
}

func (h codexHook) args() []string {
	command, hash, key := tomlString(h.command), tomlString(h.hash), tomlString(codexHookKey)
	return []string{
		"-c", "features.hooks=true",
		"-c", fmt.Sprintf(`hooks={PreToolUse=[{matcher="*",hooks=[{type="command",command=%s,timeout=%d}]}],state={%s={trusted_hash=%s}}}`,
			command, codexHookTimeout, key, hash),
	}
}

// tomlString quotes s as a TOML basic string, which a JSON string is, as long as
// nothing is escaped that needn't be.
func tomlString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// codexHookHash is the trust hash Codex 0.163.0 gives this hook: sha256 of the hook's
// identity as compact JSON with sorted keys (SP-03). Codex has changed how it hashes
// since, so the preflight takes the hash Codex reports when this one is off.
func codexHookHash(command string) string {
	type handler struct {
		Async   bool   `json:"async"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
		Type    string `json:"type"`
	}
	identity := struct {
		EventName string    `json:"event_name"`
		Hooks     []handler `json:"hooks"`
		Matcher   string    `json:"matcher"`
	}{"pre_tool_use", []handler{{Command: command, Timeout: codexHookTimeout, Type: "command"}}, "*"}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf) // serde_json escapes no HTML, so neither does this
	enc.SetEscapeHTML(false)
	_ = enc.Encode(identity)
	data := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// codexArgsAllowGate refuses what a person typed that would switch the gate off or
// let a hook Codex doesn't trust run. Their arguments come after omni's, so their
// -c would win.
func codexArgsAllowGate(args []string) error {
	for _, a := range args {
		if a == "--dangerously-bypass-hook-trust" {
			return refuse("--dangerously-bypass-hook-trust would run hooks nobody trusted, a repository's included")
		}
	}
	var err error
	typed(args, "--config", "-c", func(v string) {
		key, _, _ := strings.Cut(v, "=")
		key = strings.TrimSpace(key)
		if err == nil && (key == "hooks" || strings.HasPrefix(key, "hooks.") || key == "features" || key == "features.hooks" || strings.HasPrefix(key, "features.hooks.")) {
			err = refuse("your -c %s would change the hooks omni's gate runs in", key)
		}
	})
	for _, flag := range []string{"--disable", "--enable"} {
		typed(args, flag, "", func(v string) {
			if err == nil && v == "hooks" {
				err = refuse("your %s hooks would change the hooks omni's gate runs in", flag)
			}
		})
	}
	return err
}

// codexUserConfig is what a person typed that changes Codex's config, so the
// preflight sees what the launch will.
func codexUserConfig(args []string) []string {
	var out []string
	typed(args, "--config", "-c", func(v string) { out = append(out, "-c", v) })
	typed(args, "--profile", "-p", func(v string) { out = append(out, "--profile", v) })
	for _, flag := range []string{"--enable", "--disable"} {
		typed(args, flag, "", func(v string) { out = append(out, flag, v) })
	}
	return out
}

// codexPreflight asks Codex, through `codex app-server`'s hooks/list with the
// launch's own config, whether the hook will run: it has to be listed, enabled and
// trusted. A missing hook is a refusal, as that is how hooks switched off show
// (SP-08). If the hook is listed with a hash other than the one omni seeded, it is
// seeded again with Codex's, once: the hash covers the command, which is omni's own.
func codexPreflight(ctx context.Context, run PreflightRun, hook codexHook, user []string) ([]string, []string, error) {
	for attempt := 0; ; attempt++ {
		hooks, err := codexHooksList(ctx, run, append(hook.args(), user...))
		if err != nil {
			return nil, nil, refuse("omni couldn't check that Codex will run its hook: %v", err)
		}
		var ours *codexHookInfo
		var others []string
		for i := range hooks {
			h := &hooks[i]
			if h.EventName != "preToolUse" {
				continue
			}
			if h.HandlerType == "command" && h.Command == hook.command && ours == nil {
				ours = h
			} else if h.Enabled {
				others = append(others, h.Key)
			}
		}
		switch {
		case ours == nil:
			return nil, nil, refuse("Codex doesn't list omni's hook, so hooks are switched off for it, by a managed setting or your config")
		case !ours.Enabled:
			return nil, nil, refuse("Codex lists omni's hook as disabled")
		case ours.TrustStatus == "trusted" || ours.TrustStatus == "managed":
			if err := codexProbe(ctx, run, hook.command); err != nil {
				return nil, nil, err
			}
			var warnings []string
			if len(others) > 0 {
				warnings = append(warnings, fmt.Sprintf("Codex runs other PreToolUse hooks beside omni's gate (%s), and one that changes a call's input could change it after the gate saw it", strings.Join(others, ", ")))
			}
			return hook.args(), warnings, nil
		case attempt == 0 && strings.HasPrefix(ours.CurrentHash, "sha256:") && ours.CurrentHash != hook.hash:
			hook.hash = ours.CurrentHash
		default:
			return nil, nil, refuse("Codex doesn't trust omni's hook (%s)", ours.TrustStatus)
		}
	}
}

// codexProbe runs the hook's command the way Codex does, through $SHELL -lc, with a
// call the gate always refuses, and checks the answer is that refusal and nothing
// else. Codex reads anything but a clean deny as no objection, so a shell startup
// file that prints, a command that can't run or a gate that can't be reached would
// each let every tool through. This finds them before the agent starts.
func codexProbe(ctx context.Context, run PreflightRun, command string) error {
	ctx, cancel := context.WithTimeout(ctx, codexPreflightTimeout)
	defer cancel()
	shell := "/bin/sh"
	for _, kv := range run.Env {
		if v, ok := strings.CutPrefix(kv, "SHELL="); ok && v != "" {
			shell = v
		}
	}
	cmd := exec.CommandContext(ctx, shell, "-lc", command)
	cmd.Env = run.Env
	cmd.Dir = run.Dir
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"OmniProbe","tool_name":"omni_probe","tool_input":{}}`)
	out, err := cmd.Output()
	if err != nil {
		return refuse("omni's hook didn't run the way Codex will run it: %v", err)
	}
	var answer struct {
		Specific struct {
			Event    string `json:"hookEventName"`
			Decision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	if dec.Decode(&answer) != nil || dec.More() || answer.Specific.Event != "PreToolUse" || answer.Specific.Decision != "deny" {
		return refuse("omni's hook printed something Codex couldn't read as its answer, so Codex would run every tool. "+
			"Codex runs hooks through %s -lc: check that its startup files print nothing", shell)
	}
	return nil
}

type codexHookInfo struct {
	Key         string `json:"key"`
	EventName   string `json:"eventName"`
	HandlerType string `json:"handlerType"`
	Command     string `json:"command"`
	Enabled     bool   `json:"enabled"`
	TrustStatus string `json:"trustStatus"`
	CurrentHash string `json:"currentHash"`
}

// codexHooksList runs `codex <config> app-server` and asks it hooks/list for the
// launch's folder. It is Codex's own reading of the config, so omni doesn't have to
// keep up with how Codex layers it.
func codexHooksList(ctx context.Context, run PreflightRun, config []string) ([]codexHookInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, codexPreflightTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, run.Binary, append(append([]string{}, config...), "app-server")...)
	cmd.Env = run.Env
	cmd.Dir = run.Dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &limitedWriter{n: 4096}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	send := func(v any) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = stdin.Write(append(data, '\n'))
		return err
	}
	if err := send(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{
		"clientInfo":   map[string]any{"name": "omni", "title": "omni", "version": "1"},
		"capabilities": nil,
	}}); err != nil {
		return nil, err
	}
	lines := bufio.NewScanner(stdout)
	lines.Buffer(nil, 16<<20)
	reply := func(id int) (json.RawMessage, error) {
		for lines.Scan() {
			var msg struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(lines.Bytes(), &msg) != nil || msg.ID == nil || *msg.ID != id {
				continue
			}
			if msg.Error != nil {
				return nil, errors.New(msg.Error.Message)
			}
			return msg.Result, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("app-server didn't answer in %s", codexPreflightTimeout)
		}
		if why := strings.TrimSpace(stderr.String()); why != "" {
			return nil, fmt.Errorf("app-server ended: %s", why)
		}
		return nil, errors.New("app-server ended without answering")
	}
	if _, err := reply(1); err != nil {
		return nil, err
	}
	if err := send(map[string]any{"method": "initialized"}); err != nil {
		return nil, err
	}
	if err := send(map[string]any{"id": 2, "method": "hooks/list", "params": map[string]any{"cwds": []string{run.Dir}}}); err != nil {
		return nil, err
	}
	result, err := reply(2)
	if err != nil {
		return nil, err
	}
	var list struct {
		Data []struct {
			Hooks []codexHookInfo `json:"hooks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		return nil, fmt.Errorf("hooks/list: %w", err)
	}
	var out []codexHookInfo
	for _, entry := range list.Data {
		out = append(out, entry.Hooks...)
	}
	return out, nil
}

// limitedWriter keeps the first n bytes written to it.
type limitedWriter struct {
	mu  sync.Mutex
	buf strings.Builder
	n   int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n > 0 {
		k := min(len(p), l.n)
		l.n -= k
		l.buf.Write(p[:k])
	}
	return len(p), nil
}

func (l *limitedWriter) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
