package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

const (
	// maxLine bounds one request or reply. It is well past what a message can be, so
	// that what refuses a big message is the check that can say why.
	maxLine = 4 << 20
	// callTimeout bounds one call. Nothing the bridge does waits on a model, but a
	// message the rules ask about waits on a person's answer, as a step in omni's
	// browser can. It is the taint gate's own bound, which a person's answer has too.
	callTimeout = 3500 * time.Second

	// serverError is the start of JSON-RPC's range for a server's own errors.
	serverError = -32000

	// ToolsChangedHeader on a reply says the server's tools have changed since the
	// agent last listed them, as omni's browser's do once it starts after failing to.
	// The relay tells the agent with list_changed, which the server's tools capability
	// says it sends, and an agent that doesn't follow it lists them when it next does.
	ToolsChangedHeader = "Omni-Tools-Changed"
)

// toolsChanged is MCP's notification that the server's tools have changed.
var toolsChanged = []byte(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`)

// Path is where a session's requests go on the bridge socket.
func Path(t Ticket) string { return firstparty.URL + "/" + string(t.Session) }

// BrowserPath is where a session's requests to omni's browser go on the same socket
// (BR-33). The daemon serves it only to a launch whose person turned the browser on.
func BrowserPath(t Ticket) string {
	return "http://" + firstparty.Host + "/browser/" + string(t.Session)
}

// Relay is the agent's end of the bridge. It passes each line on in to the daemon's
// socket, and what comes back on out, until in ends. All of the meaning is in the
// daemon, so a call that can't get through fails as that call, and the agent carries
// on: a daemon can come back while it runs.
func Relay(ctx context.Context, t Ticket, in io.Reader, out io.Writer) error {
	return relay(ctx, t, Path(t), in, out)
}

// RelayBrowser is Relay for omni's browser: the same, to the browser's path.
func RelayBrowser(ctx context.Context, t Ticket, in io.Reader, out io.Writer) error {
	return relay(ctx, t, BrowserPath(t), in, out)
}

func relay(ctx context.Context, t Ticket, to string, in io.Reader, out io.Writer) error {
	client := &http.Client{
		Timeout: callTimeout,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", t.Socket)
		}},
	}
	defer client.CloseIdleConnections()
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 0, 64<<10), maxLine)
	for lines.Scan() {
		line := bytes.TrimSpace(lines.Bytes())
		if len(line) == 0 {
			continue
		}
		reply, changed, err := post(ctx, client, t, to, line)
		if err != nil {
			reply = failed(line, err)
		}
		if len(reply) > 0 {
			if _, err := out.Write(append(reply, '\n')); err != nil {
				return err
			}
		}
		// After the reply, so the agent has its answer before it lists them again.
		if changed {
			if _, err := out.Write(append(slices.Clone(toolsChanged), '\n')); err != nil {
				return err
			}
		}
	}
	return lines.Err()
}

// post sends one line and returns the reply, and whether the server's tools changed.
func post(ctx context.Context, client *http.Client, t Ticket, to string, line []byte) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(line))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+t.Secret)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, errors.New("the omni daemon isn't answering, so this didn't happen")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLine))
	switch {
	case err != nil:
		return nil, false, err
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, false, errors.New("the omni daemon doesn't recognize this session's ticket")
	case resp.StatusCode >= http.StatusBadRequest:
		return nil, false, fmt.Errorf("the omni daemon refused this: %s", bytes.TrimSpace(body))
	}
	return bytes.TrimSpace(body), resp.Header.Get(ToolsChangedHeader) != "", nil
}

// failed is a call's failure as a reply. A notification gets no reply, however it went.
func failed(line []byte, why error) []byte {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(line, &req) != nil || len(req.ID) == 0 || string(req.ID) == "null" {
		return nil
	}
	reply, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": serverError, "message": why.Error()},
	})
	if err != nil {
		return nil
	}
	return reply
}
