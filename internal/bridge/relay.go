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
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

const (
	// maxLine bounds one request or reply. It is well past what a message can be, so
	// that what refuses a big message is the check that can say why.
	maxLine = 4 << 20
	// callTimeout bounds one call. Nothing the bridge does waits on a model.
	callTimeout = 2 * time.Minute
	// browserTimeout bounds one call to omni's browser, which can wait on a person's
	// answer. It is the taint gate's own bound, which a person's answer has too.
	browserTimeout = 3500 * time.Second

	// serverError is the start of JSON-RPC's range for a server's own errors.
	serverError = -32000
)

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
	return relay(ctx, t, Path(t), callTimeout, in, out)
}

// RelayBrowser is Relay for omni's browser: the same, to the browser's path, with
// room for a step to wait on a person.
func RelayBrowser(ctx context.Context, t Ticket, in io.Reader, out io.Writer) error {
	return relay(ctx, t, BrowserPath(t), browserTimeout, in, out)
}

func relay(ctx context.Context, t Ticket, to string, timeout time.Duration, in io.Reader, out io.Writer) error {
	client := &http.Client{
		Timeout: timeout,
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
		reply, err := post(ctx, client, t, to, line)
		if err != nil {
			reply = failed(line, err)
		}
		if len(reply) == 0 {
			continue
		}
		if _, err := out.Write(append(reply, '\n')); err != nil {
			return err
		}
	}
	return lines.Err()
}

func post(ctx context.Context, client *http.Client, t Ticket, to string, line []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(line))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+t.Secret)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("the omni daemon isn't answering, so this didn't happen")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLine))
	switch {
	case err != nil:
		return nil, err
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, errors.New("the omni daemon doesn't recognize this session's ticket")
	case resp.StatusCode >= http.StatusBadRequest:
		return nil, fmt.Errorf("the omni daemon refused this: %s", bytes.TrimSpace(body))
	}
	return bytes.TrimSpace(body), nil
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
