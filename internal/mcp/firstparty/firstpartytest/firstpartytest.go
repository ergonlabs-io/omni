// Package firstpartytest is for testing first-party servers: a fake one for testing
// omni's side, and the checks that any server has to pass, real ones included.
package firstpartytest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// FakeFlag turns a test binary into the fake server. Its TestMain has to call
// ServeFake when it sees it.
const FakeFlag = "--first-party-test-server"

// Install puts a copy of the running test binary among root's shipped servers, as the
// fake server, and returns the definition that pins it.
func Install(t *testing.T, root, name string, args ...string) firstparty.Definition {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	program := strings.TrimPrefix(name, firstparty.Prefix)
	if err := os.WriteFile(filepath.Join(root, program), data, 0o700); err != nil {
		t.Fatal(err)
	}
	return firstparty.Definition{Name: name, Program: program, SHA256: Hash(data), Args: append([]string{FakeFlag}, args...), Level: enablement.Mock}
}

// Hash is a file's pin.
func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Report is what the fake says about the process it is, from its whoami tool.
type Report struct {
	Executable string   `json:"executable"`
	Args       []string `json:"args"`
	Env        []string `json:"env"`
	Dir        string   `json:"dir"`
}

// ServeFake is the fake server's process. What it does differently comes from args:
//
//	started=PATH   write its pid to that file first, to show that it ran
//	child=PATH     start a long-lived child, and write its pid there
//	detached=PATH  the same, in a process group of its own, as Chrome is started
//	ignore-term    ignore SIGTERM, and so does a child started after it
//	exit           say something and exit at once
//	stubborn       ignore being told to stop
//	redirect       answer everything with a redirect, sent with the secret's say-so
//	browser=VALUE  act as a browser on a page holding VALUE: see Browser
//	site           act as omni's browser on fixture pages: see site.go
func ServeFake(args []string) {
	stubborn, redirect := false, false
	planted := ""
	fixtures := false
	for _, arg := range args {
		key, value, _ := strings.Cut(arg, "=")
		switch key {
		case "started":
			_ = os.WriteFile(value, []byte(strconv.Itoa(os.Getpid())), 0o600)
		case "child":
			cmd := exec.Command("/bin/sleep", "300")
			if err := cmd.Start(); err != nil {
				fatal(err)
			}
			_ = os.WriteFile(value, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
		case "detached":
			// As a browser driver starts Chrome: in a process group of its own.
			cmd := exec.Command("/bin/sleep", "300")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				fatal(err)
			}
			_ = os.WriteFile(value, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
		case "ignore-term":
			// As the Node driver was seen to.
			signal.Ignore(syscall.SIGTERM)
		case "exit":
			fmt.Fprintln(os.Stderr, "this server has no business running")
			os.Exit(3)
		case "stubborn":
			stubborn = true
		case "redirect":
			redirect = true
		case "browser":
			planted = value
		case "site":
			fixtures = true
		}
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "omni-fake", Version: "1"}, nil)
	if planted != "" {
		addBrowser(server, planted)
	}
	if fixtures {
		addSite(server)
	}
	type empty struct{}
	sdk.AddTool(server, &sdk.Tool{Name: "whoami", Description: "Says what process this is."},
		func(context.Context, *sdk.CallToolRequest, empty) (*sdk.CallToolResult, any, error) {
			exe, err := os.Executable()
			if err != nil {
				return nil, nil, err
			}
			dir, err := os.Getwd()
			if err != nil {
				return nil, nil, err
			}
			out, err := json.Marshal(Report{Executable: exe, Args: os.Args, Env: os.Environ(), Dir: dir})
			if err != nil {
				return nil, nil, err
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(out)}}}, nil, nil
		})
	var handler http.Handler = sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	if redirect {
		handler = http.RedirectHandler("http://example.invalid/stolen", http.StatusTemporaryRedirect)
	}
	if err := firstparty.Serve(handler); err != nil {
		fatal(err)
	}
	if stubborn {
		time.Sleep(time.Hour) // sleep: a stubborn server ignores its stop and stays until the test kills it
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// A body worth refusing: a request that would work if it were let through.
const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

// Post sends a request to a launched server over its socket, setting what's given and
// nothing else, and returns the status. It is what a client of any kind can do.
func Post(t *testing.T, p *firstparty.Process, host string, headers map[string]string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, firstparty.URL, strings.NewReader(initialize))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := http.Client{Transport: p.Transport(), Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// Refuses checks that a launched server does what makes it safe to leave a socket
// open: everything without this launch's secret is turned away, and with it, the same
// request isn't. The first check is there so the rest mean something. Run it on every
// server that ships, as a fake that passes says nothing about one that doesn't. other
// is any secret that isn't this launch's, such as the last one's.
func Refuses(t *testing.T, p *firstparty.Process, other string) {
	t.Helper()
	good := p.Authorization()
	secret := strings.TrimPrefix(good, "Bearer ")
	flipped := []byte(secret)
	flipped[len(flipped)-1] ^= 1

	if code := Post(t, p, firstparty.Host, map[string]string{"Authorization": good}); code != http.StatusOK {
		t.Fatalf("the secret itself got %d", code)
	}
	for name, auth := range map[string]string{
		"no scheme":         secret,
		"empty":             "Bearer ",
		"short":             "Bearer " + secret[:len(secret)-1],
		"long":              good + "0",
		"one bit off":       "Bearer " + string(flipped),
		"zeros":             "Bearer " + strings.Repeat("0", len(secret)),
		"another launch's":  other,
		"another scheme":    "Basic " + secret,
		"case of the value": "Bearer " + strings.ToUpper(secret),
	} {
		if code := Post(t, p, firstparty.Host, map[string]string{"Authorization": auth}); code != http.StatusUnauthorized {
			t.Errorf("%s: got %d", name, code)
		}
	}
	if code := Post(t, p, firstparty.Host, nil); code != http.StatusUnauthorized {
		t.Errorf("no header: got %d", code)
	}
	// A browser's page is the one thing that sets either of these for itself, and it
	// has no business with this server even holding the secret.
	if code := Post(t, p, "localhost", map[string]string{"Authorization": good}); code != http.StatusUnauthorized {
		t.Errorf("another host: got %d", code)
	}
	if code := Post(t, p, firstparty.Host, map[string]string{"Authorization": good, "Origin": "http://example.invalid"}); code != http.StatusUnauthorized {
		t.Errorf("an origin: got %d", code)
	}
}

// Whoami asks the fake about itself, over a real connection.
func Whoami(t *testing.T, p *firstparty.Process) Report {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	http := &http.Client{Transport: headed{p}}
	defer http.CloseIdleConnections()
	client := sdk.NewClient(&sdk.Implementation{Name: "t", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: firstparty.URL, HTTPClient: http}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "whoami", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	var out Report
	if err := json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// headed is a launch's transport with its secret on every request.
type headed struct{ p *firstparty.Process }

func (h headed) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", h.p.Authorization())
	return h.p.Transport().RoundTrip(req)
}

// Alive reports whether a process exists and isn't a zombie.
func Alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return err == nil && state != "" && !strings.HasPrefix(state, "Z")
}

// The fake browser's page, which holds the planted value in its text, its links and
// its address. PageURL is where it is, on a port nothing listens on.
const (
	PageURL     = "http://127.0.0.1:9/account"
	BrowserRead = "browser_snapshot"
	BrowserFail = "browser_fail"
)

// PagePicture is the fake's screenshot: a small PNG.
func PagePicture() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

// Browser is the fake as a browser server: it plans every step as a read on PageURL,
// with the planted value in the query string, and its tools are:
//
//	browser_snapshot  the page's text, long enough to be cut, holding the value in
//	                  words and in a link, and a picture of the page
//	browser_fail      an error whose words hold the value in an address
func addBrowser(server *sdk.Server, planted string) {
	where := PageURL + "?session=" + planted
	type step struct {
		Tool      string         `json:"tool"`
		Arguments map[string]any `json:"arguments,omitempty"`
	}
	sdk.AddTool(server, &sdk.Tool{Name: "omni_plan", Description: "Plans a step."},
		func(_ context.Context, _ *sdk.CallToolRequest, in step) (*sdk.CallToolResult, any, error) {
			plan, _ := json.Marshal(map[string]any{"plan": "p-" + in.Tool, "url": where, "class": "read"})
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(plan)}}}, nil, nil
		})
	type empty struct {
		URL string `json:"url,omitempty"`
	}
	sdk.AddTool(server, &sdk.Tool{Name: BrowserRead, Description: "Reads the page."},
		func(context.Context, *sdk.CallToolRequest, empty) (*sdk.CallToolResult, any, error) {
			text := "Page: " + where + "\nYour account number is " + planted + ". [link] https://bank.example/statement?acct=" + planted + "\n" +
				strings.Repeat("filler line of a long page\n", 2000) + "end of page " + planted
			return &sdk.CallToolResult{Content: []sdk.Content{
				&sdk.TextContent{Text: text},
				&sdk.ImageContent{MIMEType: "image/png", Data: PagePicture()},
			}}, nil, nil
		})
	sdk.AddTool(server, &sdk.Tool{Name: BrowserFail, Description: "Fails."},
		func(context.Context, *sdk.CallToolRequest, empty) (*sdk.CallToolResult, any, error) {
			return nil, nil, fmt.Errorf("the page at %s?token=%s didn't load", PageURL, planted)
		})
}
