// Package fakeagent stands in for Claude Code and Codex in tests. A test binary runs
// Main when it is started as one, through a script that sets Env. It speaks enough of
// stream-json and app-server for omni's headless driver, and answers the status
// commands omni reads. It is never a real agent, holds no login, and its only network
// call goes to the base URL omni gives it, which a test points at a mock.
//
// What it does in a turn is in the message: a message with "call" in it makes a model
// call first, "ask" asks permission to run a command and says what it was told,
// "wait" runs until it is interrupted, "expired" fails as an expired login does, and
// "tool" runs a tool. Anything else is answered "hi: <message>".
package fakeagent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
)

// Env names the agent the test binary is to be: "claude" or "codex".
const Env = "FAKE_AGENT"

// LogEnv, if set, is a file each run appends its arguments and every line it reads to.
const LogEnv = "FAKE_AGENT_LOG"

// SignedOutEnv, if set to a file that exists, makes the status command say signed out.
const SignedOutEnv = "FAKE_AGENT_SIGNED_OUT"

// Script is a shell script that runs bin as the agent kind. It's what a test points
// omni.conf's binary at.
func Script(bin, kind string) string {
	return fmt.Sprintf("#!/bin/sh\n%s=%s exec %q \"$@\"\n", Env, kind, bin)
}

// Main runs the agent named in Env and returns its exit code.
func Main() int {
	kind := os.Getenv(Env)
	args := os.Args[1:]
	record("args: " + strings.Join(args, " "))
	if slices.Contains(args, "--version") {
		if kind == "codex" {
			fmt.Println("codex-cli 0.200.0")
		} else {
			fmt.Println("2.1.318 (Claude Code)")
		}
		return 0
	}
	signedOut := false
	if path := os.Getenv(SignedOutEnv); path != "" {
		_, err := os.Stat(path)
		signedOut = err == nil
	}
	switch {
	case kind == "claude" && len(args) >= 2 && args[0] == "auth" && args[1] == "status":
		fmt.Printf(`{"loggedIn":%t,"authMethod":"claude.ai","subscriptionType":"pro","email":"someone@example.com"}`+"\n", !signedOut)
		return 0
	case kind == "codex" && len(args) >= 2 && args[0] == "login" && args[1] == "status":
		if signedOut {
			fmt.Fprintln(os.Stderr, "Not logged in")
			return 1
		}
		fmt.Fprintln(os.Stderr, "Logged in using ChatGPT")
		return 0
	case kind == "claude" && slices.Contains(args, "--input-format=stream-json"):
		return claude(os.Stdin, os.Stdout)
	case kind == "codex" && slices.Contains(args, "app-server"):
		return codex(os.Stdin, os.Stdout)
	}
	fmt.Fprintf(os.Stderr, "fake %s: nothing to do for %q\n", kind, args)
	return 2
}

func record(line string) {
	path := os.Getenv(LogEnv)
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}

// call makes one model call to the base URL omni set, which is its proxy.
func call(baseEnv, path, body string) {
	base := os.Getenv(baseEnv)
	if base == "" {
		return
	}
	resp, err := http.Post(strings.TrimRight(base, "/")+path, "application/json", strings.NewReader(body))
	if err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

type lines struct {
	sc  *bufio.Scanner
	out io.Writer
}

func newLines(in io.Reader, out io.Writer) *lines {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	return &lines{sc: sc, out: out}
}

func (l *lines) next() (map[string]any, bool) {
	for l.sc.Scan() {
		record(l.sc.Text())
		var m map[string]any
		if json.Unmarshal(l.sc.Bytes(), &m) == nil {
			return m, true
		}
	}
	return nil, false
}

func (l *lines) send(v any) {
	data, _ := json.Marshal(v)
	l.out.Write(append(data, '\n'))
}

func str(m map[string]any, path ...string) string {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[p]
	}
	switch v := cur.(type) {
	case string:
		return v
	case float64:
		return fmt.Sprint(v)
	}
	return ""
}

// claudeText is the text of a stream-json user line.
func claudeText(m map[string]any) string {
	msg, _ := m["message"].(map[string]any)
	switch c := msg["content"].(type) {
	case string:
		return c
	case []any:
		var out []string
		for _, b := range c {
			if bm, ok := b.(map[string]any); ok {
				out = append(out, str(bm, "text"))
			}
		}
		return strings.Join(out, "")
	}
	return ""
}

func claude(in io.Reader, out io.Writer) int {
	l := newLines(in, out)
	l.send(map[string]any{"type": "system", "subtype": "init", "session_id": "fake", "model": "fake-model"})
	text := func(s string) {
		l.send(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": s}}}})
	}
	done := func() {
		l.send(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "ok"})
	}
	for {
		m, ok := l.next()
		if !ok {
			return 0
		}
		if m["type"] != "user" {
			continue
		}
		msg := claudeText(m)
		if strings.Contains(msg, "call") {
			call("ANTHROPIC_BASE_URL", "/v1/messages", `{"model":"fake-model","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`)
		}
		switch {
		case strings.Contains(msg, "expired"):
			l.send(map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": "Invalid API key · Please run /login"})
		case strings.Contains(msg, "ask"):
			l.send(map[string]any{"type": "control_request", "request_id": "perm-1", "request": map[string]any{
				"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]any{"command": "ls"}, "tool_use_id": "toolu_1",
			}})
			for {
				r, ok := l.next()
				if !ok {
					return 0
				}
				if r["type"] == "control_response" && str(r, "response", "request_id") == "perm-1" {
					text("told " + str(r, "response", "response", "behavior"))
					break
				}
			}
			done()
		case strings.Contains(msg, "wait"):
			text("waiting")
			for {
				r, ok := l.next()
				if !ok {
					return 0
				}
				if r["type"] == "control_request" && str(r, "request", "subtype") == "interrupt" {
					l.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": str(r, "request_id")}})
					l.send(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": ""})
					break
				}
			}
		case strings.Contains(msg, "tool"):
			l.send(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
				map[string]any{"type": "tool_use", "id": "toolu_2", "name": "Read", "input": map[string]any{"file_path": "/tmp/x"}},
			}}})
			l.send(map[string]any{"type": "user", "message": map[string]any{"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "toolu_2", "content": "contents"},
			}}})
			text("read it")
			done()
		default:
			text("hi: " + msg)
			done()
		}
	}
}

func codex(in io.Reader, out io.Writer) int {
	l := newLines(in, out)
	thread := "thr_fake"
	turns, messages := 0, 0
	reply := func(id any, result any) { l.send(map[string]any{"id": id, "result": result}) }
	notify := func(method string, params any) { l.send(map[string]any{"method": method, "params": params}) }
	message := func(turn, text string) {
		messages++
		notify("item/completed", map[string]any{"threadId": thread, "turnId": turn, "item": map[string]any{"type": "agentMessage", "id": fmt.Sprintf("msg_%d", messages), "text": text}})
	}
	end := func(turn, status string, errMsg string) {
		t := map[string]any{"id": turn, "status": status, "items": []any{}}
		if errMsg != "" {
			t["error"] = map[string]any{"message": errMsg}
		}
		notify("turn/completed", map[string]any{"threadId": thread, "turn": t})
	}
	for {
		m, ok := l.next()
		if !ok {
			return 0
		}
		id := m["id"]
		switch m["method"] {
		case "initialize":
			reply(id, map[string]any{"userAgent": "codex-fake"})
		case "thread/start":
			reply(id, map[string]any{"thread": map[string]any{"id": thread}})
			notify("thread/started", map[string]any{"thread": map[string]any{"id": thread}})
		case "turn/start":
			turns++
			turn := fmt.Sprintf("turn_%d", turns)
			reply(id, map[string]any{"turn": map[string]any{"id": turn, "status": "inProgress", "items": []any{}}})
			notify("turn/started", map[string]any{"threadId": thread, "turn": map[string]any{"id": turn, "status": "inProgress"}})
			params, _ := m["params"].(map[string]any)
			input, _ := params["input"].([]any)
			var msg string
			for _, i := range input {
				if im, ok := i.(map[string]any); ok {
					msg += str(im, "text")
				}
			}
			if strings.Contains(msg, "call") {
				call("OPENAI_BASE_URL", "/responses", `{"model":"fake-model","input":"hi"}`)
			}
			switch {
			case strings.Contains(msg, "expired"):
				end(turn, "failed", "unexpected status 401 Unauthorized: your access token could not be refreshed, please log in again")
			case strings.Contains(msg, "ask"):
				notify("item/started", map[string]any{"item": map[string]any{"type": "commandExecution", "id": "cmd_1", "command": "ls", "status": "inProgress"}})
				l.send(map[string]any{"id": 900, "method": "item/commandExecution/requestApproval", "params": map[string]any{
					"threadId": thread, "turnId": turn, "itemId": "cmd_1", "command": "ls", "reason": "to look",
				}})
				var decision string
				for decision == "" {
					r, ok := l.next()
					if !ok {
						return 0
					}
					if fmt.Sprint(r["id"]) == "900" && r["method"] == nil {
						decision = str(r, "result", "decision")
					}
				}
				status := "completed"
				if decision != "accept" {
					status = "declined"
				}
				notify("item/completed", map[string]any{"item": map[string]any{"type": "commandExecution", "id": "cmd_1", "command": "ls", "status": status, "aggregatedOutput": "", "exitCode": 0}})
				message(turn, "told "+decision)
				end(turn, "completed", "")
			case strings.Contains(msg, "wait"):
				message(turn, "waiting")
				for {
					r, ok := l.next()
					if !ok {
						return 0
					}
					if r["method"] == "turn/interrupt" {
						reply(r["id"], map[string]any{})
						end(turn, "interrupted", "")
						break
					}
				}
			default:
				message(turn, "hi: "+msg)
				end(turn, "completed", "")
			}
		case "hooks/list":
			params, _ := m["params"].(map[string]any)
			cwds, _ := params["cwds"].([]any)
			cwd := ""
			if len(cwds) > 0 {
				cwd, _ = cwds[0].(string)
			}
			reply(id, map[string]any{"data": []any{map[string]any{"cwd": cwd, "hooks": codexHooks(os.Args[1:]), "warnings": []any{}, "errors": []any{}}}})
		case nil:
			// a response or a notification such as initialized
		default:
			if id != nil {
				l.send(map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "no"}})
			}
		}
	}
}
