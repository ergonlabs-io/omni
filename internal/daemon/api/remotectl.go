package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

// Remote control: a person on a paired device is a client of this daemon, over the
// relay, end to end encrypted between the two daemons. Their client speaks this
// protocol to its own daemon, asks it with remote.connect to reach this one, and
// from then on its frames come here as they are.
//
// This side, a remote client is a connection like any other but for two things.
// Its grants are only those this device's person gave that device, read from its
// pin, never "*". And it is cut off the moment the pin stops allowing it: the
// daemon's link closes the stream on a revoke, a pause or a change of grants, and
// every call checks again before it runs.
//
// A remote client never has a terminal here, so it never gets an approval token,
// and a yes to a tainted session's approval can't come from one (D47).

const (
	// grantRemoteConnect lets a client reach a paired device's daemon through this
	// one. Only the local owner holds it, through "*": a remote client can't go on
	// to a third device.
	grantRemoteConnect = "remote.connect"

	// remoteConnectWait bounds how long remote.connect waits for the other device.
	remoteConnectWait = 30 * time.Second

	// remoteClientPrefix starts the name of every remote client's identity. A local
	// client can't take a name that starts with it, so none can pass for one.
	remoteClientPrefix = "peer:"
)

// CodeUnreachable is a paired device that didn't answer remote.connect.
const CodeUnreachable = "unreachable"

// NotifyRemoteClosed tells a client whose connection was piped to a paired device
// that the other device ended it, and why. The connection closes after it.
const NotifyRemoteClosed = "remote.closed"

// RemoteGrantable is what a paired device can be given, which is what a person on
// it needs to follow a session, talk to it, answer its approvals and run it (stop,
// interrupt, start one in a project). Anything else is this device's own business,
// for its local owner.
//
// A pin's grants are a ceiling, never access of their own: a paired device is a
// scoped client, and gets each grant only on the sessions that sharing gives its
// person's devices (my-devices, or a peer: entry bound to its key) at a level that
// includes it, through the same checks as a named client. A device nothing is shared
// with sees nothing. Escalations and their dismissal stay the local owner's.
var RemoteGrantable = []string{grantApproval, grantObserve, grantPrompt, grantManage}

// RemoteGrants is the grants of grants that a remote client can hold, sorted, once
// each. A pin that somehow lists more gives no more than this.
func RemoteGrants(grants []string) []string {
	var out []string
	for _, g := range RemoteGrantable {
		if slices.Contains(grants, g) {
			out = append(out, g)
		}
	}
	return out
}

// FrameConn is what a client connection is carried on: a WebSocket, or a stream
// from a paired device. Receive blocks for the next frame and fails once it is
// closed; Send has until deadline.
type FrameConn interface {
	Receive() ([]byte, error)
	Send(frame []byte, deadline time.Time) error
	Close() error
}

// wsFrames is a WebSocket as a FrameConn.
type wsFrames struct{ ws *websocket.Conn }

func (w wsFrames) Receive() ([]byte, error) {
	var data []byte
	err := websocket.Message.Receive(w.ws, &data)
	return data, err
}

func (w wsFrames) Send(frame []byte, deadline time.Time) error {
	if err := w.ws.SetWriteDeadline(deadline); err != nil {
		return err
	}
	return websocket.Message.Send(w.ws, string(frame))
}

func (w wsFrames) Close() error { return w.ws.Close() }

// RemoteClient is who a remote connection is from, by this device's word: never
// anything the other device said of itself.
type RemoteClient struct {
	// Peer is this device's name for the paired device (D33).
	Peer string
	// Key is the fingerprint of its pinned identity key.
	Key string
	// PriorKeys are fingerprints of keys its pin succeeded, by verified succession:
	// the same device, so a peer: entry bound to one of them still reaches it.
	PriorKeys []string
	// Own says this device's person marked it as one of their own devices (omni
	// peers mine). Only then is it in my-devices or can a peer: entry name it.
	Own bool
	// Grants is what its pin allowed when the stream opened.
	Grants []string
	// Check reads the pin now and says why the device may no longer do what grant
	// allows, or nil if it may. Nil checks nothing more.
	Check func(grant string) error
}

// ServeRemote serves a client on a paired device, carried on t, until it hangs up
// or is cut off. The caller has checked that the device's pin allows it.
func (s *Server) ServeRemote(t FrameConn, rc RemoteClient) {
	rc.Grants = RemoteGrants(rc.Grants)
	s.serveFrames(t, func(c *conn) { c.remote = &rc })
}

// remoteRefused logs a remote client's call refused for its grants: who, which
// method and why, and nothing it sent. method is one the table has, so it is
// omni's word and not the client's.
func (c *conn) remoteRefused(method, why string) {
	if c.remote == nil {
		return
	}
	c.s.logf("api: remote call refused: peer=%s method=%s why=%s", c.remote.Peer, method, why)
}

// remoteStillMay checks, for a remote client, that its pin still allows the call
// it is about to make. Grants are read at the stream's opening; this reads them now,
// so a revoke or a narrowing that the link hasn't acted on yet still stops a call.
func (c *conn) remoteStillMay(method, grant string) error {
	if c.remote == nil || grant == "" || c.remote.Check == nil {
		return nil
	}
	if err := c.remote.Check(grant); err != nil {
		c.remoteRefused(method, "pin")
		c.cancel()
		return fail(rpcServerError, CodeNotPermitted, "%v", err)
	}
	return nil
}

// remoteIdentity is a remote client's identity: the name this device gave the
// paired device and the client's own name, so approvals it decides say which
// device they came from.
func remoteIdentity(rc *RemoteClient, p ClientInfo) string {
	return clientKey(remoteClientPrefix+rc.Peer+"/"+p.Name, p.ID)
}

// RemoteConnectParams names the paired device to reach, by this device's name for it.
type RemoteConnectParams struct {
	Device string `json:"device"`
}

// RemoteConnectResult says which device the connection now goes to: its name here
// and its pinned key's fingerprint. Every frame after this one is the other
// daemon's, starting with the daemon.hello the client sends next.
type RemoteConnectResult struct {
	Device string `json:"device"`
	Key    string `json:"key"`
}

// RemoteClosedParams is why a connection to a paired device ended. Reason is a
// code: paused, revoked, grants_changed, sharing_changed, refused, lost, left, closed, or others.
type RemoteClosedParams struct {
	Device  string `json:"device"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// PeerStream is a remote control stream to a paired device's daemon.
type PeerStream interface {
	// Send queues a frame for the other daemon, waiting for room until ctx ends or
	// the stream does.
	Send(ctx context.Context, frame []byte) error
	// Frames is what the other daemon sent, in order. It isn't closed: Done is.
	Frames() <-chan []byte
	// Done is closed when the stream has ended, for either side's reason.
	Done() <-chan struct{}
	// Reason is why it ended, once Done is closed.
	Reason() string
	// Close ends it from this side, telling the other.
	Close(reason string)
}

// PeerControl opens remote control streams to paired devices.
type PeerControl interface {
	// Dial opens a stream to the paired device this device's person called device,
	// and waits for that device to accept it. key is its pinned key's fingerprint.
	// A refusal is a *RemoteRefused.
	Dial(ctx context.Context, device string) (s PeerStream, key string, err error)
}

// RemoteRefused is a paired device, or this one, refusing a remote control stream.
type RemoteRefused struct {
	Reason  string // a code
	Message string // for a person
}

func (e *RemoteRefused) Error() string { return e.Message }

func (c *call) remoteConnect(p RemoteConnectParams) (RemoteConnectResult, error) {
	ctl := c.s.cfg.PeerControl
	switch {
	case c.c.remote != nil:
		return RemoteConnectResult{}, fail(rpcServerError, CodeNotPermitted, "a remote client can't go on to another device")
	case p.Device == "":
		return RemoteConnectResult{}, invalidParams("device is required")
	case ctl == nil:
		return RemoteConnectResult{}, fail(rpcServerError, CodeNotFound, "this daemon has no relay connections: list relays in omni.conf's [relay] urls and restart it")
	}
	c.c.mu.Lock()
	busy := len(c.c.subs)+len(c.c.watches)+len(c.c.panes)+c.c.waiting > 0
	c.c.mu.Unlock()
	if busy {
		return RemoteConnectResult{}, invalidParams("remote.connect has to come straight after daemon.hello, on a connection with nothing else open")
	}
	ctx, cancel := context.WithTimeout(c.ctx, remoteConnectWait)
	defer cancel()
	st, key, err := ctl.Dial(ctx, p.Device)
	var refused *RemoteRefused
	switch {
	case errors.As(err, &refused):
		return RemoteConnectResult{}, fail(rpcServerError, CodeNotPermitted, "%s", refused.Message)
	case errors.Is(err, context.DeadlineExceeded) && c.ctx.Err() == nil:
		return RemoteConnectResult{}, fail(rpcServerError, CodeUnreachable,
			"%q didn't answer: it may be offline, not connected to a relay, or not pair with this device any more", p.Device)
	case err != nil:
		return RemoteConnectResult{}, fail(rpcServerError, CodeNotFound, "%v", err)
	}
	c.c.startPipe(p.Device, st)
	return RemoteConnectResult{Device: p.Device, Key: key}, nil
}

// startPipe makes the connection a pipe to st. The reply to remote.connect is
// queued before anything the other daemon sends, as that only answers the client.
func (c *conn) startPipe(device string, st PeerStream) {
	c.pipe = st
	c.later.Go(func() {
		defer st.Close("left")
		for {
			select {
			case f := <-st.Frames():
				if !c.send(f) {
					return
				}
			case <-st.Done():
			drain:
				for {
					select {
					case f := <-st.Frames():
						if !c.send(f) {
							return
						}
					default:
						break drain
					}
				}
				reason := st.Reason()
				c.notify(NotifyRemoteClosed, RemoteClosedParams{Device: device, Reason: reason, Message: remoteClosedWords(device, reason)})
				c.hangUp()
				return
			case <-c.ctx.Done():
				return
			}
		}
	})
}

// remoteClosedWords says why a stream to device ended, for a person.
func remoteClosedWords(device, reason string) string {
	switch reason {
	case "paused":
		return "peer traffic is paused (omni peers pause) on one of the two devices, which cuts off remote control"
	case "revoked":
		return "one of the two devices no longer pairs with the other (revoked, or its grant ran out)"
	case RemoteWhySharingChanged:
		return "what " + device + " shares with this device may have changed: connect again to see what it shares now"
	case "grants_changed":
		return "what " + device + " lets this device do changed: connect again to go on with what it allows now"
	case "lost":
		return "part of the connection to " + device + " was lost on the way: connect again"
	case "too_slow":
		return "the connection to " + device + " fell too far behind: connect again"
	case "left":
		return "the other end hung up"
	}
	return "the connection to " + device + " ended (" + reason + ")"
}

// remoteName reports whether a client's name is one only a remote client has.
func remoteName(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), remoteClientPrefix)
}

// DialVia connects to the daemon at socket, saying hello as local, asks it to reach
// the paired device it calls device, and says hello there as remote. The Client it
// returns talks to that device's daemon, whose hello result it returns, with the
// grants that device gives this one.
func DialVia(ctx context.Context, socket string, local HelloParams, device string, remote HelloParams) (*Client, HelloResult, RemoteConnectResult, error) {
	c, _, err := Dial(ctx, socket, local)
	if err != nil {
		return nil, HelloResult{}, RemoteConnectResult{}, err
	}
	var reached RemoteConnectResult
	if err := c.Call(ctx, "remote.connect", RemoteConnectParams{Device: device}, &reached); err != nil {
		c.Close()
		return nil, HelloResult{}, RemoteConnectResult{}, err
	}
	var hello HelloResult
	if err := c.Call(ctx, "daemon.hello", remote, &hello); err != nil {
		c.Close()
		return nil, HelloResult{}, RemoteConnectResult{}, err
	}
	return c, hello, reached, nil
}
