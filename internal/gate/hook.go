package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Hook is the hook command both agents run: it passes the call on stdin to the gate
// at url and writes the answer for the agent to stdout. Codex lets a tool run on
// anything but a deny it can read, including a hook that times out or fails, so this
// turns every outcome that isn't the gate's own allow into a deny, and does so by
// deadline, ahead of the hook's timeout.
//
// It returns what to write. The caller writes it whatever happens, and a deny on a
// signal or a panic too: see DenyReply.
func Hook(ctx context.Context, url string, stdin io.Reader, deadline time.Duration) []byte {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	call, err := io.ReadAll(io.LimitReader(stdin, maxCall+1))
	if err != nil || len(call) > maxCall {
		return Reply(deny("the gate couldn't read this call"))
	}
	// A start event asks nothing, so it has nothing to refuse: whatever happens, it
	// is answered with nothing. One that doesn't reach the gate leaves its
	// conversation unannounced, which the gate treats as a resume.
	var head struct {
		Event string `json:"hook_event_name"`
	}
	if json.Unmarshal(call, &head) == nil && startEvent(head.Event) {
		// Well inside the start hook's own timeout, which is far shorter than a
		// tool call's: a start that outlives it is one the agent stopped waiting for.
		ctx, cancel := context.WithTimeout(ctx, min(deadline, startDeadline))
		defer cancel()
		_ = postStart(ctx, url, call)
		return nil
	}
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		return Reply(deny("the gate's address isn't omni's"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(call))
	if err != nil {
		return Reply(deny("the gate couldn't be reached"))
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Reply(deny("nobody answered in time"))
		}
		return Reply(deny("the gate couldn't be reached, so nothing runs"))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		return Reply(deny("the gate gave no answer, so nothing runs"))
	}
	// The gate's allow is exactly {}. A deny is passed on as it came, as it is the
	// shape Codex reads. Anything else is no answer.
	if string(bytes.TrimSpace(body)) == "{}" {
		return nil
	}
	if isDeny(body) {
		return body
	}
	return Reply(deny("the gate gave no answer, so nothing runs"))
}

// DenyReply is what the hook command writes when it can't finish, as on a signal.
func DenyReply() []byte {
	return Reply(deny("the gate was stopped before it answered, so nothing runs"))
}

func isDeny(body []byte) bool {
	var out struct {
		Specific struct {
			Event    string `json:"hookEventName"`
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return false
	}
	return out.Specific.Event == "PreToolUse" && out.Specific.Decision == "deny" && strings.TrimSpace(out.Specific.Reason) != ""
}

// postStart sends a start event to the gate at url and drops the answer.
func postStart(ctx context.Context, url string, call []byte) error {
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		return errors.New("the gate's address isn't omni's")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(call))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.Body.Close()
}
