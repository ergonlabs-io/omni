package nudge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

const maxHookBody = 1 << 20

// HookServer takes the agent's lifecycle hooks on 127.0.0.1, at a path nobody can
// guess. It only listens: every answer is {}, which says "no opinion", so a hook can
// never approve or deny anything or change what the agent does.
type HookServer struct {
	mon  *Monitor
	ln   net.Listener
	srv  *http.Server
	path string
}

// ListenHooks starts a hook server feeding mon.
func ListenHooks(mon *Monitor) (*HookServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		ln.Close()
		return nil, err
	}
	h := &HookServer{mon: mon, ln: ln, path: "/idle/" + hex.EncodeToString(b[:])}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+h.path, h.serve)
	h.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = h.srv.Serve(ln) }()
	return h, nil
}

// URL is where the agent's hooks post.
func (h *HookServer) URL() string { return "http://" + h.ln.Addr().String() + h.path }

// Origin is URL's scheme, host and port.
func (h *HookServer) Origin() string { return "http://" + h.ln.Addr().String() }

// Close stops the server.
func (h *HookServer) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := h.srv.Shutdown(ctx); err != nil {
		return h.srv.Close()
	}
	return nil
}

func (h *HookServer) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHookBody+1))
	if err == nil && len(body) <= maxHookBody {
		var call struct {
			Event string `json:"hook_event_name"`
		}
		if json.Unmarshal(body, &call) == nil {
			h.mon.Hook(call.Event)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, "{}")
}
