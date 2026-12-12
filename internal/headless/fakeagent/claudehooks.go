package fakeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"
)

// SandboxProxy stands in for Claude Code's sandbox network proxy: what runs in the
// sandbox, and every http hook while the sandbox is on, goes through it. Like Claude
// Code 2.1.318's, it answers 403 for loopback and anything else it isn't allowed, so
// nothing behind it reaches omni.
type SandboxProxy struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

// NewSandboxProxy starts one on loopback. Close it when done.
func NewSandboxProxy() *SandboxProxy {
	p := &SandboxProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Method+" "+r.URL.String())
		p.mu.Unlock()
		http.Error(w, "Connection blocked by network allowlist", http.StatusForbidden)
	}))
	return p
}

// Seen is every request the proxy refused, as "METHOD url".
func (p *SandboxProxy) Seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

// ClaudeDecision is what Claude Code made of its PreToolUse hooks for one call.
type ClaudeDecision struct {
	Deny   bool
	Reason string
	// Ran counts the hooks that matched the call.
	Ran int
}

// ClaudePreToolUse runs the PreToolUse hooks in settings, the JSON of a --settings,
// for one call the way Claude Code 2.1.318 does with its sandbox on:
//   - an http hook is POSTed through proxy, the sandbox's network proxy;
//   - a command hook runs outside the sandbox, through /bin/sh -c, in env, with the
//     call on stdin. Exit 2 blocks; exit 0 with a hookSpecificOutput deny blocks;
//     anything else on exit 0 is no objection;
//   - a hook that fails (an http status that isn't 2xx, a command that exits other
//     than 0 or 2, a timeout) blocks only with onFailure "block", and is ignored
//     otherwise.
func ClaudePreToolUse(settings string, call []byte, proxy string, env []string) (ClaudeDecision, error) {
	var conf struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string       `json:"matcher"`
				Hooks   []claudeHook `json:"hooks"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(settings), &conf); err != nil {
		return ClaudeDecision{}, fmt.Errorf("settings: %w", err)
	}
	var head struct {
		Tool string `json:"tool_name"`
	}
	if err := json.Unmarshal(call, &head); err != nil {
		return ClaudeDecision{}, fmt.Errorf("call: %w", err)
	}
	var d ClaudeDecision
	for _, group := range conf.Hooks.PreToolUse {
		if ok, _ := path.Match(group.Matcher, head.Tool); group.Matcher != "" && group.Matcher != "*" && !ok {
			continue
		}
		for _, h := range group.Hooks {
			d.Ran++
			deny, reason, failed := h.run(call, proxy, env)
			if failed != nil && h.OnFailure == "block" {
				deny, reason = true, "hook failed; blocking (onFailure: \"block\"): "+failed.Error()
			}
			if deny {
				return ClaudeDecision{Deny: true, Reason: reason, Ran: d.Ran}, nil
			}
		}
	}
	return d, nil
}

type claudeHook struct {
	Type      string `json:"type"`
	URL       string `json:"url"`
	Command   string `json:"command"`
	Timeout   int    `json:"timeout"`
	OnFailure string `json:"onFailure"`
}

// claudeHookWait bounds one hook here, whatever its timeout says, so a test can't
// hang on one.
const claudeHookWait = 30 * time.Second

func (h claudeHook) run(call []byte, proxy string, env []string) (deny bool, reason string, failed error) {
	wait := claudeHookWait
	if h.Timeout > 0 && time.Duration(h.Timeout)*time.Second < wait {
		wait = time.Duration(h.Timeout) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	switch h.Type {
	case "http":
		via, err := url.Parse(proxy)
		if err != nil {
			return false, "", err
		}
		client := &http.Client{
			Transport: &http.Transport{Proxy: http.ProxyURL(via), DialContext: (&net.Dialer{}).DialContext},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(call))
		if err != nil {
			return false, "", err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return false, "", err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return false, "", fmt.Errorf("status code %d", resp.StatusCode)
		}
		deny, reason := claudeDeny(body)
		return deny, reason, nil
	case "command":
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", h.Command)
		cmd.Env = env
		cmd.Stdin = bytes.NewReader(call)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		cmd.WaitDelay = time.Second
		err := cmd.Run()
		var exit *exec.ExitError
		switch {
		case ctx.Err() != nil:
			return false, "", errors.New("timed out")
		case errors.As(err, &exit) && exit.ExitCode() == 2:
			return true, strings.TrimSpace(stderr.String()), nil
		case err != nil:
			return false, "", fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
		}
		deny, reason := claudeDeny(stdout.Bytes())
		return deny, reason, nil
	}
	return false, "", fmt.Errorf("hook type %q", h.Type)
}

// claudeDeny reads a hook's answer the way Claude Code does: a hookSpecificOutput deny
// blocks, and anything else, text included, is no objection.
func claudeDeny(out []byte) (bool, string) {
	var answer struct {
		Specific struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal(bytes.TrimSpace(out), &answer) != nil {
		return false, ""
	}
	return answer.Specific.Decision == "deny", answer.Specific.Reason
}

// ClaudeSessionStart runs the SessionStart hooks in settings for one start, the way
// Claude Code does: a group with no matcher, or "*", runs for every source, and one
// that names a source only for that. A start hook blocks nothing, so what one says or
// how it fails is only counted. It returns how many ran and how many failed.
func ClaudeSessionStart(settings, source, conversation string, env []string) (ran, failed int, err error) {
	var conf struct {
		Hooks struct {
			SessionStart []struct {
				Matcher string       `json:"matcher"`
				Hooks   []claudeHook `json:"hooks"`
			} `json:"SessionStart"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(settings), &conf); err != nil {
		return 0, 0, fmt.Errorf("settings: %w", err)
	}
	call, err := json.Marshal(map[string]any{"session_id": conversation, "hook_event_name": "SessionStart", "source": source, "transcript_path": "/fake", "cwd": "/"})
	if err != nil {
		return 0, 0, err
	}
	for _, group := range conf.Hooks.SessionStart {
		if group.Matcher != "" && group.Matcher != "*" && group.Matcher != source {
			continue
		}
		for _, h := range group.Hooks {
			ran++
			if _, _, fail := h.run(call, "", env); fail != nil {
				failed++
			}
		}
	}
	return ran, failed, nil
}
