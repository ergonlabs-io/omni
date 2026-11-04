package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
)

// VertexAnthropicVersion is the anthropic_version a request to Claude on Vertex carries,
// in its body: Vertex takes it there and not in a header.
const VertexAnthropicVersion = "vertex-2023-10-16"

// vertexModelRe is a model ID as Vertex puts it in a path: a name, with an @date on
// older models. Nothing else goes into a URL.
var vertexModelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(@[0-9]{8})?$`)

// AnthropicVertex is Claude on Google Vertex AI. It speaks the Messages API, so the
// decoder, the cache breakpoints, the images and the usage are Anthropic's. What is
// different is the address, which holds the project, the location and the model, and
// the body, which has no model and carries the API version. The credential is a
// short-lived OAuth token, and it comes from a backend's api_key_helper: omni signs in
// to nothing itself.
type AnthropicVertex struct{ c *client }

// NewAnthropicVertex builds the adapter for o.VertexProject in o.VertexLocation
// (global if that is empty). A BaseURL replaces the location's host, which only a test
// needs.
func NewAnthropicVertex(o Options) (*AnthropicVertex, error) {
	if !config.ValidVertexProject(o.VertexProject) {
		return nil, fmt.Errorf("%s: %q isn't a Google Cloud project ID", FamilyAnthropicVertex, o.VertexProject)
	}
	location := o.VertexLocation
	if location == "" {
		location = config.VertexDefaultLocation
	}
	if !config.ValidVertexLocation(location) {
		return nil, fmt.Errorf("%s: %q isn't a Vertex location", FamilyAnthropicVertex, location)
	}
	h := http.Header{}
	switch {
	case o.BearerToken != "":
		h.Set("Authorization", "Bearer "+o.BearerToken)
	case o.APIKey != "":
		h.Set("Authorization", "Bearer "+o.APIKey)
	}
	c, err := newClient(FamilyAnthropicVertex, config.VertexHost(location), "", o, h)
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/anthropic/models/",
		c.base, url.PathEscape(o.VertexProject), url.PathEscape(location))
	c.setKey = func(h http.Header, key string) { h.Set("Authorization", "Bearer "+key) }
	c.classify = anthropicKind
	c.noList = true
	c.newDecoder = func() decoder {
		return &anthropicDecoder{turn: newTurnCounting(FamilyAnthropicVertex, FamilyAnthropic), blocks: map[int]*anthropicBlock{}}
	}
	c.prepare = func(c *client, req Request) (string, error) {
		if err := c.checkVertex(req); err != nil {
			return "", err
		}
		return prefix + req.Model + ":streamRawPredict", nil
	}
	return &AnthropicVertex{c: c}, nil
}

// Family implements Provider.
func (a *AnthropicVertex) Family() string { return FamilyAnthropicVertex }

// Stream implements Provider.
func (a *AnthropicVertex) Stream(ctx context.Context, req Request) (Stream, error) {
	return a.c.stream(ctx, req)
}

// checkVertex checks a request the way checkBody does, for a body that has no model, and
// refuses what this API doesn't carry, naming it. The model is in the address, so what
// comes back to the person is the feature, before anything has been sent.
func (c *client) checkVertex(req Request) error {
	invalid := func(format string, args ...any) error {
		return &Error{Family: c.family, Kind: KindInvalidRequest, Message: fmt.Sprintf(format, args...)}
	}
	if !vertexModelRe.MatchString(req.Model) {
		return invalid("%q can't be a Vertex model ID: it is a name, with an @date on older models", req.Model)
	}
	if len(c.headers.Values("Anthropic-Beta")) > 0 {
		return unsupported(c, "the anthropic-beta header (beta features)")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(req.Body, &top); err != nil {
		return invalid("request body: %v", err)
	}
	if string(top["stream"]) != "true" {
		return invalid(`request body does not set "stream": true`)
	}
	if _, ok := top["model"]; ok {
		return invalid("request body names a model, and Vertex takes it in the address and refuses it in the body")
	}
	if string(top["anthropic_version"]) != `"`+VertexAnthropicVersion+`"` {
		return invalid("request body doesn't set anthropic_version to %q", VertexAnthropicVersion)
	}
	for key, feature := range map[string]string{
		"mcp_servers":    "the MCP connector (mcp_servers)",
		"anthropic_beta": "beta features (anthropic_beta)",
		"container":      "containers and skills (container)",
	} {
		if _, ok := top[key]; ok {
			return unsupported(c, feature)
		}
	}
	return vertexFeatures(c, top)
}

func unsupported(c *client, feature string) error {
	return &Error{
		Family:  c.family,
		Kind:    KindInvalidRequest,
		Message: "a request using " + feature + " can't go to Claude on Vertex, which doesn't support it, so it was not sent",
	}
}

// vertexBlock is the part of a content block that says what kind it is.
type vertexBlock struct {
	Type   string `json:"type"`
	Source *struct {
		Type string `json:"type"`
	} `json:"source"`
	Content json.RawMessage `json:"content"`
}

// vertexFeatures finds server tools, and images and documents by URL or by file ID, in
// a body. It reads the structure and not the bytes of an image.
func vertexFeatures(c *client, top map[string]json.RawMessage) error {
	var tools []struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if raw := top["tools"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &tools); err != nil {
			return &Error{Family: c.family, Kind: KindInvalidRequest, Message: "request body: tools: " + err.Error()}
		}
	}
	for _, t := range tools {
		if t.Type != "" && t.Type != "custom" {
			return unsupported(c, fmt.Sprintf("the server tool %q", t.Type))
		}
	}
	var messages []struct {
		Content json.RawMessage `json:"content"`
	}
	if raw := top["messages"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &messages); err != nil {
			return &Error{Family: c.family, Kind: KindInvalidRequest, Message: "request body: messages: " + err.Error()}
		}
	}
	for _, m := range messages {
		if feature := vertexContentFeature(m.Content, 0); feature != "" {
			return unsupported(c, feature)
		}
	}
	return nil
}

// vertexContentFeature looks through a message's content, and through a tool result's
// content, for something Vertex doesn't take. It gives up on deep nesting.
func vertexContentFeature(raw json.RawMessage, depth int) string {
	var blocks []vertexBlock
	if depth > 4 || json.Unmarshal(raw, &blocks) != nil {
		return "" // a string, or nothing to look into
	}
	for _, b := range blocks {
		switch {
		case b.Source != nil && b.Source.Type == "url":
			return "a URL " + b.Type + " source (images must be sent as base64)"
		case b.Source != nil && b.Source.Type == "file":
			return "the Files API (a file " + b.Type + " source)"
		case b.Type == "server_tool_use", b.Type == "mcp_tool_use", b.Type == "mcp_tool_result",
			strings.HasSuffix(b.Type, "_tool_result") && b.Type != "tool_result":
			return fmt.Sprintf("server tools (a %q block)", b.Type)
		}
		if f := vertexContentFeature(b.Content, depth+1); f != "" {
			return f
		}
	}
	return ""
}
