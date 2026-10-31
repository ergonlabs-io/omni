package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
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

	mu     sync.Mutex
	failed error
	gone   chan struct{}
}

// connect opens a connection over a transport that is ready to use, and takes over
// closer. A server's instructions, in whatever form it sends them, go unread: they
// are text that a server wants put in front of a model.
func connect(ctx context.Context, t sdk.Transport, closer func(), why func() error) (*client, error) {
	c := &client{closer: closer, gone: make(chan struct{})}
	omni := sdk.NewClient(&sdk.Implementation{Name: "omni", Version: "1"}, &sdk.ClientOptions{
		Capabilities: &sdk.ClientCapabilities{},
	})
	session, err := omni.Connect(ctx, t, nil)
	if err != nil {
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
	}()
	return c, nil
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

// toolDef is one tool a server offers. bytes is the size of its whole definition.
type toolDef struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	Annotations json.RawMessage
	bytes       int
}

// catalog is what a server offers once it has been asked. skipped counts the tools
// left out for a name that can't be shown or a definition too big to use.
type catalog struct {
	tools   []toolDef
	bytes   int64
	skipped int
}

// list fetches the server's tools, sorted by name.
func (c *client) list(ctx context.Context) (catalog, error) {
	var out catalog
	seen := map[string]bool{}
	params := &sdk.ListToolsParams{}
	for range maxCatalogPages {
		page, err := c.session.ListTools(ctx, params)
		if err != nil {
			return catalog{}, err
		}
		for _, tool := range page.Tools {
			def, size, err := definition(tool)
			switch {
			case err != nil, !validName.MatchString(tool.Name), size > maxToolBytes, seen[tool.Name], len(out.tools) >= maxTools:
				out.skipped++
				continue
			}
			seen[tool.Name] = true
			out.bytes += int64(size)
			out.tools = append(out.tools, def)
		}
		if params.Cursor = page.NextCursor; params.Cursor == "" {
			break
		}
	}
	slices.SortFunc(out.tools, func(a, b toolDef) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func definition(tool *sdk.Tool) (toolDef, int, error) {
	if tool == nil {
		return toolDef{}, 0, errors.New("no tool")
	}
	whole, err := json.Marshal(tool)
	if err != nil {
		return toolDef{}, 0, err
	}
	schema, err := json.Marshal(tool.InputSchema)
	if err != nil {
		return toolDef{}, 0, err
	}
	def := toolDef{Name: tool.Name, Description: tool.Description, InputSchema: schema, bytes: len(whole)}
	if tool.Annotations != nil {
		if def.Annotations, err = json.Marshal(tool.Annotations); err != nil {
			return toolDef{}, 0, err
		}
	}
	return def, len(whole), nil
}

// toolResult is the answer to a call.
type toolResult struct {
	Content    []sdk.Content
	Structured any
	IsError    bool
}

func (c *client) callTool(ctx context.Context, name string, arguments json.RawMessage) (toolResult, error) {
	res, err := c.session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		return toolResult{}, err
	}
	return toolResult{Content: res.Content, Structured: res.StructuredContent, IsError: res.IsError}, nil
}

// answered reports whether an error is the server's own, which means it read the
// request and said so. Anything else leaves open what became of it.
func answered(err error) (message string, ok bool) {
	var wire *jsonrpc.Error
	if errors.As(err, &wire) {
		return wire.Message, true
	}
	return "", false
}

// describe says what a content block is, for one that doesn't reach the model.
func describe(content sdk.Content) string {
	switch content.(type) {
	case *sdk.ImageContent:
		return "image"
	case *sdk.AudioContent:
		return "audio"
	case *sdk.ResourceLink:
		return "resource link"
	case *sdk.EmbeddedResource:
		return "resource"
	}
	return fmt.Sprintf("%T", content)
}

// cut shortens a server's text for an error message.
func cut(s string, limit int) string {
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}
