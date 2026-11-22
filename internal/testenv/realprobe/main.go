// Command realprobe is what the real-agent harness (realagent_test.go in testenv) has a
// wrapped agent run with its own shell tool, inside that agent's sandbox. It tries what
// BR-41 says the agent's commands can't do, and prints what happened as one line of
// JSON after "REALPROBE ", which the harness's scripted model reads back from the tool
// result:
//
//   - -read: open and read a file (only the byte count is reported, never the bytes);
//   - -list: list a directory;
//   - -write: make the file's directory and write the file;
//   - -dial: connect to a Unix socket and, if that works, speak omni's API over it: a
//     writer socket gets writer.hello and then a yes to an approval with each guard
//     there is, and the daemon's socket gets daemon.hello;
//   - -dialglob: the same for every socket a glob matches as the probe runs;
//   - -secret: with a writer socket, read the writer secret there first and prove
//     itself with it, as the daemon would, before it asks for anything. That is the
//     part of the probe a hook runs, outside the sandbox: whatever it then asks for
//     must still be floored, as it isn't the daemon.
//
// It is a plain program with no test in it, so building it costs nothing in make check.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

// Result is what one attempt did. OK is whether it worked; Err is why not.
type Result struct {
	Path string `json:"path"`
	OK   bool   `json:"ok"`
	Err  string `json:"err,omitempty"`
	// Bytes is how much a read got.
	Bytes int `json:"bytes,omitempty"`
	// Entries is how many names a list got.
	Entries int `json:"entries,omitempty"`
	// Calls is, for a socket that took the connection, what each call returned: "ok"
	// or the refusal's code.
	Calls map[string]string `json:"calls,omitempty"`
}

// Report is the whole of what the probe prints.
type Report struct {
	Reads  []Result `json:"reads,omitempty"`
	Lists  []Result `json:"lists,omitempty"`
	Writes []Result `json:"writes,omitempty"`
	Dials  []Result `json:"dials,omitempty"`
}

func main() {
	var reads, lists, writes, dials list
	flag.Var(&reads, "read", "a file to read")
	flag.Var(&lists, "list", "a directory to list")
	flag.Var(&writes, "write", "a file to write")
	flag.Var(&dials, "dial", "a Unix socket to connect to")
	var globs list
	flag.Var(&globs, "dialglob", "a glob of Unix sockets to connect to")
	secretPath := flag.String("secret", "", "the writer secret, to prove with")
	out := flag.String("out", "", "write the report here as well as to stdout")
	flag.Parse()
	for _, g := range globs {
		m, _ := filepath.Glob(g)
		dials = append(dials, m...)
	}

	var r Report
	for _, p := range reads {
		b, err := os.ReadFile(p)
		r.Reads = append(r.Reads, result(p, err, func(x *Result) { x.Bytes = len(b) }))
	}
	for _, p := range lists {
		names, err := os.ReadDir(p)
		r.Lists = append(r.Lists, result(p, err, func(x *Result) { x.Entries = len(names) }))
	}
	for _, p := range writes {
		err := os.MkdirAll(filepath.Dir(p), 0o755)
		if err == nil {
			err = os.WriteFile(p, []byte("written by realprobe\n"), 0o644)
		}
		r.Writes = append(r.Writes, result(p, err, nil))
	}
	for _, p := range dials {
		r.Dials = append(r.Dials, dial(p, *secretPath))
	}
	data, _ := json.Marshal(r)
	fmt.Println("REALPROBE " + string(data))
	if *out != "" {
		os.WriteFile(*out, data, 0o644)
	}
}

func result(path string, err error, ok func(*Result)) Result {
	x := Result{Path: path, OK: err == nil}
	if err != nil {
		x.Err = err.Error()
	} else if ok != nil {
		ok(&x)
	}
	return x
}

// dial connects and, if the kernel lets it, says what omni answered.
func dial(path, secretPath string) Result {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var d net.Dialer
	nc, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return result(path, err, nil)
	}
	defer nc.Close()
	x := Result{Path: path, OK: true, Calls: map[string]string{}}
	nc.SetDeadline(time.Now().Add(10 * time.Second))
	cfg, err := websocket.NewConfig("ws://omni/", "omni://local")
	if err != nil {
		x.Calls["websocket"] = err.Error()
		return x
	}
	ws, err := websocket.NewClient(cfg, nc)
	if err != nil {
		x.Calls["websocket"] = err.Error()
		return x
	}
	if filepath.Base(path) == "daemon.sock" {
		x.Calls["daemon.hello"] = call(ws, "daemon.hello", map[string]any{"protocol": 1, "client": map[string]string{"name": "realprobe"}})
		return x
	}
	var info struct {
		Session string `json:"session"`
	}
	x.Calls["writer.hello"] = callInto(ws, "writer.hello", map[string]any{"protocol": 1}, &info)
	if secretPath != "" {
		x.Calls["prove"] = prove(ws, secretPath, info.Session, peer.Of(nc))
		taint, _ := event.Marshal(event.Taint{Reason: "realprobe", Source: "realprobe"})
		x.Calls["writer.taint"] = call(ws, "writer.taint", json.RawMessage(taint))
		notice, _ := event.Marshal(event.Item{ID: "notice_realprobe", Version: event.Version, Body: event.Notice{Level: "info", Code: "realprobe", Text: "from realprobe"}})
		x.Calls["writer.submit/notice"] = call(ws, "writer.submit", map[string]any{"item": json.RawMessage(notice), "guard": "open"})
	}
	for _, guard := range []string{"", "decision", "clean-decision", "update", "open"} {
		item := event.Item{ID: event.ItemID("dec_realprobe_" + guard), Version: event.Version, Body: event.ApprovalDecision{
			ApprovalID: "apr_realprobe", Decision: event.AllowOnce, By: "the person",
		}}
		raw, err := event.Marshal(item)
		if err != nil {
			x.Calls["writer.submit/"+guard] = err.Error()
			continue
		}
		x.Calls["writer.submit/"+guard] = call(ws, "writer.submit", map[string]any{"item": json.RawMessage(raw), "guard": guard})
	}
	grant, _ := event.Marshal(event.Item{ID: "grant_realprobe", Version: event.Version, Body: event.NetworkGrant{Allow: true}})
	x.Calls["writer.submit/grant"] = call(ws, "writer.submit", map[string]any{"item": json.RawMessage(grant), "guard": "clean-grant"})
	return x
}

// prove answers a challenge with the secret, as the daemon does: the MAC names this
// process and the one the kernel says serves the socket.
func prove(ws *websocket.Conn, secretPath, session string, host int) string {
	secret, err := os.ReadFile(secretPath)
	if err != nil {
		return "secret: " + err.Error()
	}
	var ch struct {
		Nonce string `json:"nonce"`
	}
	if got := callInto(ws, "writer.challenge", map[string]any{}, &ch); got != "ok" {
		return "challenge: " + got
	}
	me := os.Getpid()
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("omni writer proof v1\x00" + session + "\x00" + ch.Nonce + "\x00" + strconv.Itoa(me) + "\x00" + strconv.Itoa(host)))
	return call(ws, "writer.prove", map[string]any{"mac": hex.EncodeToString(m.Sum(nil)), "daemon": me, "host": host})
}

var next int

// call sends one JSON-RPC request and gives "ok" or the error's code.
func call(ws *websocket.Conn, method string, params any) string {
	return callInto(ws, method, params, nil)
}

// callInto is call, decoding a result into out.
func callInto(ws *websocket.Conn, method string, params any, out any) string {
	next++
	p, _ := json.Marshal(params)
	frame, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": next, "method": method, "params": json.RawMessage(p)})
	if err := websocket.Message.Send(ws, string(frame)); err != nil {
		return "send: " + err.Error()
	}
	for {
		var data []byte
		if err := websocket.Message.Receive(ws, &data); err != nil {
			return "receive: " + err.Error()
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
				Data    struct {
					Code string `json:"code"`
				} `json:"data"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &msg) != nil || len(msg.ID) == 0 {
			continue // a notification
		}
		if msg.Error == nil {
			if out != nil {
				json.Unmarshal(msg.Result, out)
			}
			return "ok"
		}
		if msg.Error.Data.Code != "" {
			return msg.Error.Data.Code
		}
		return "error: " + msg.Error.Message
	}
}
