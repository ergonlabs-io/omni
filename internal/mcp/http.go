package mcp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

// closeWait bounds telling a server the session is over.
const closeWait = 2 * time.Second

// httpTransport talks Streamable HTTP. It runs in the daemon, so no sandbox stands
// between it and the network. That is why an approval names the URL and says so,
// and why a redirect is refused: what was approved is the one place this goes. Only
// what the file gave is sent, and the file has no way to name a credential.
type httpTransport struct {
	url     string
	headers map[string]string
	http    *http.Client
	deliver func(context.Context, []byte)

	mu      sync.Mutex
	session string
	version string
}

func newHTTP(s Server, c *client) *httpTransport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &httpTransport{
		url:     s.URL,
		headers: s.Headers,
		deliver: c.deliver,
		http: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (t *httpTransport) setVersion(v string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.version = v
}

func (t *httpTransport) request(ctx context.Context, method string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, t.url, body)
	if err != nil {
		return nil, err
	}
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.session != "" {
		req.Header.Set("Mcp-Session-Id", t.session)
	}
	if t.version != "" {
		req.Header.Set("MCP-Protocol-Version", t.version)
	}
	return req, nil
}

func (t *httpTransport) send(ctx context.Context, body []byte) (bool, error) {
	req, err := t.request(ctx, http.MethodPost, bytes.NewReader(body))
	if err != nil {
		return true, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := t.http.Do(req)
	if err != nil {
		// The transport's errors quote the URL, which is on the log already.
		return true, err
	}
	defer resp.Body.Close()
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		t.mu.Lock()
		t.session = id
		t.mu.Unlock()
	}
	limited := io.LimitReader(resp.Body, maxMessage+1)
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return true, fmt.Errorf("the server says %s: it wants credentials, and omni has none to give it", resp.Status)
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return true, fmt.Errorf("the server redirected the request (%s), which omni doesn't follow", resp.Status)
	case resp.StatusCode == http.StatusNotFound && req.Header.Get("Mcp-Session-Id") != "":
		return true, errors.New("the server has ended this session")
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return true, fmt.Errorf("the server answered %s: %s", resp.Status, cut(strings.ToValidUTF8(string(text), "�"), 300))
	case resp.StatusCode == http.StatusAccepted, resp.StatusCode == http.StatusNoContent:
		return true, nil
	}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if kind == "text/event-stream" {
		return true, t.stream(ctx, limited)
	}
	data, err := io.ReadAll(limited)
	if err != nil {
		return true, err
	}
	if len(data) > maxMessage {
		return true, errors.New("the server sent a message over the size limit")
	}
	t.deliver(ctx, data)
	return true, nil
}

// stream reads one response's events, which can be requests of the client as well
// as the answer. Only messages count.
func (t *httpTransport) stream(ctx context.Context, body io.Reader) error {
	in := bufio.NewReaderSize(body, 64<<10)
	var data []byte
	name := ""
	for {
		line, err := readLine(in)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		text := strings.TrimSuffix(string(line), "\r")
		switch {
		case text == "":
			if len(data) > 0 && (name == "" || name == "message") {
				t.deliver(ctx, data)
			}
			data, name = nil, ""
		case strings.HasPrefix(text, "data:"):
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(text, "data:"), " ")...)
		case strings.HasPrefix(text, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(text, "event:"))
		}
	}
}

func (t *httpTransport) close() {
	t.mu.Lock()
	session := t.session
	t.mu.Unlock()
	if session != "" {
		ctx, stop := context.WithTimeout(context.Background(), closeWait)
		defer stop()
		if req, err := t.request(ctx, http.MethodDelete, nil); err == nil {
			if resp, err := t.http.Do(req); err == nil {
				resp.Body.Close()
			}
		}
	}
	t.http.CloseIdleConnections()
}
