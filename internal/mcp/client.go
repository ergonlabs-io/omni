package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/ergonlabs-io/omni/internal/event"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

const (
	// maxMessage bounds one message from a server, and maxCatalogPages and maxTools
	// what a server can make omni keep.
	maxMessage      = 16 << 20
	maxCatalogPages = 50
	maxTools        = 2000
	// maxToolBytes is the largest definition kept. One too big to read back in a
	// result is no use to a model.
	maxToolBytes = 64 << 10
)

// client is an MCP connection. The protocol is the SDK's, in every revision, and it
// picks one with each server. What surrounds it here is what makes a server safe to
// talk to, which is to say a server is an untrusted party to it: it can answer what
// it was asked, and nothing it volunteers is acted on. A Client is built for one
// connection, because what it offers a server depends on who's listening.
type client struct {
	session *sdk.ClientSession
	closer  func()
	ctx     context.Context // ends with the connection
	cancel  context.CancelFunc

	mu     sync.Mutex
	failed error
	gone   chan struct{}

	// steps tells a pane watching a browser what its steps are doing (BR-31). Nil
	// for anything but one of omni's browsers.
	steps func(firstparty.Step)

	// acked is the resources a server has said it is now following for us, on the
	// revisions where that is a stream of its own and the SDK's Subscribe returns
	// before the server has registered anything.
	ackMu  sync.Mutex
	acked  map[string]bool
	ackNew chan struct{} // closed and replaced each time acked grows
}

// ackedAs records what a server's acknowledgement says it follows.
func (c *client) ackedAs(uris []string) {
	c.ackMu.Lock()
	defer c.ackMu.Unlock()
	if c.acked == nil {
		c.acked = map[string]bool{}
	}
	for _, uri := range uris {
		c.acked[uri] = true
	}
	if c.ackNew != nil {
		close(c.ackNew)
		c.ackNew = nil
	}
}

// forgetAck is for a resource that is no longer followed.
func (c *client) forgetAck(uri string) {
	c.ackMu.Lock()
	defer c.ackMu.Unlock()
	delete(c.acked, uri)
}

// waitAck holds until the server has acknowledged following uri, the connection
// ends, or ctx does. An update the server makes before then goes nowhere.
func (c *client) waitAck(ctx context.Context, uri string) {
	for {
		c.ackMu.Lock()
		if c.acked[uri] {
			c.ackMu.Unlock()
			return
		}
		if c.ackNew == nil {
			c.ackNew = make(chan struct{})
		}
		changed := c.ackNew
		c.ackMu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return
		case <-c.gone:
			return
		}
	}
}

// step reports a browser step to whoever is watching, if anyone can be.
func (c *client) step(s firstparty.Step) {
	if c.steps != nil {
		c.steps(s)
	}
}

// offer is what a client presents to a server.
type offer struct {
	options *sdk.ClientOptions
	roots   []*sdk.Root
	follow  func(rpc requester) follower
	record  func(event.Item) error // the session's log, for what outlives a call
}

// connect opens a connection over a transport that is ready to use, and takes over
// closer. A server's instructions, in whatever form it sends them, go unread: they
// are text that a server wants put in front of a model.
func connect(ctx context.Context, t sdk.Transport, offer offer, closer func(), why func() error) (*client, error) {
	c := &client{closer: closer, gone: make(chan struct{})}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	omni := sdk.NewClient(&sdk.Implementation{Name: "omni", Version: "1"}, offer.options)
	omni.AddRoots(offer.roots...)
	omni.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if method == "notifications/subscriptions/acknowledged" {
				if p, ok := req.GetParams().(*sdk.SubscriptionsAcknowledgedParams); ok && p != nil {
					c.ackedAs(p.Notifications.ResourceSubscriptions)
				}
			}
			return next(ctx, method, req)
		}
	})
	session, err := omni.Connect(ctx, t, nil)
	if err != nil {
		c.cancel()
		closer()
		if failure := why(); failure != nil {
			return nil, failure
		}
		return nil, err
	}
	c.session = session
	go func() {
		err := session.Wait()
		if failure := why(); failure != nil {
			err = failure
		}
		if err == nil {
			err = errors.New("the connection closed")
		}
		c.fail(err)
		c.cancel()
	}()
	return c, nil
}

// settle waits to see whether a request that got no answer took the connection with
// it. The SDK fails what's in flight before it finishes closing, so a call can return
// while the connection still looks alive, and whatever came next would be served from
// a dead server's catalog. It costs a failed request a moment on a connection that
// turns out to be fine. A request that ran out of time says nothing either way.
func (c *client) settle(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	select {
	case <-c.gone:
	case <-ctx.Done():
	case <-time.After(settleWait):
	}
}

// fail records why the connection is over. The first reason stands.
func (c *client) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failed != nil {
		return
	}
	c.failed = err
	close(c.gone)
}

func (c *client) alive() bool {
	select {
	case <-c.gone:
		return false
	default:
		return true
	}
}

func (c *client) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failed
}

// close ends the connection. The transport's own close stops the server, however
// little it cooperates.
func (c *client) close() {
	if c.cancel != nil {
		c.cancel()
	}
	if c.session != nil {
		_ = c.session.Close()
	}
	c.closer()
}

// protocol is the revision this connection settled on.
func (c *client) protocol() string {
	if c.session == nil || c.session.InitializeResult() == nil {
		return ""
	}
	return c.session.InitializeResult().ProtocolVersion
}

var errNoDefinition = errors.New("no definition")

// toolResult is the answer to a call.
type toolResult struct {
	Content    []sdk.Content
	Structured any
	IsError    bool
}

// callTool makes a call that reports its progress under token.
func (c *client) callTool(ctx context.Context, name string, arguments json.RawMessage, token string) (toolResult, error) {
	return c.callToolWith(ctx, name, arguments, token, nil)
}

// callToolWith is callTool with more in the request's _meta: what omni says about a
// call, which nothing a model writes reaches.
func (c *client) callToolWith(ctx context.Context, name string, arguments json.RawMessage, token string, meta map[string]any) (toolResult, error) {
	params := &sdk.CallToolParams{Name: name, Arguments: arguments}
	params.SetProgressToken(token)
	for k, v := range meta {
		params.Meta[k] = v
	}
	// From this revision a log level belongs to the request, and a server that
	// isn't given one mustn't log.
	if c.protocol() >= modernRevision {
		params.Meta[sdk.MetaKeyLogLevel] = "info"
	}
	res, err := c.session.CallTool(ctx, params)
	if err != nil {
		return toolResult{}, err
	}
	return toolResult{Content: res.Content, Structured: res.StructuredContent, IsError: res.IsError}, nil
}

// answered reports whether an error is the server's own, which means it read the
// request and said so. Anything else leaves open what became of it. That includes the
// SDK's own failures that it dresses as JSON-RPC errors, such as a stream that broke
// with the request on it: treating one as a refusal would tell a model a call that
// may have run didn't. A server sending these codes itself only makes its call unknown.
func answered(err error) (message string, ok bool) {
	var wire *jsonrpc.Error
	if !errors.As(err, &wire) {
		return "", false
	}
	switch wire.Code {
	case codeRejected, codeClientClosing, codeServerClosing:
		return "", false
	}
	return wire.Message, true
}

// The codes the SDK's transport layer uses for what went wrong on this side of a
// server.
const (
	codeRejected      = -32005
	codeClientClosing = -32003
	codeServerClosing = -32004
)

// settleWait is how long a connection gets to show whether it survived a failure. A
// variable for the suite that fails thousands of requests on purpose.
var settleWait = time.Second

// cut shortens a server's text for an error message.
func cut(s string, limit int) string {
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}
