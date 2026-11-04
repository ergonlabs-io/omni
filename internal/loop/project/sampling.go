package project

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/provider"
)

// SampleMessage is one message of a request that has nothing to do with the session.
type SampleMessage struct {
	Assistant bool
	Text      string
}

// Sample builds a request from nothing but what it's given: no prefix, no tools and
// none of the session. That's the point of it. The text is someone else's, and all a
// model asked this way can do is answer.
func Sample(family, model, system string, messages []SampleMessage, maxTokens int) (Request, error) {
	var b bytes.Buffer
	switch family {
	case provider.FamilyAnthropic, provider.FamilyAnthropicVertex:
		if family == provider.FamilyAnthropicVertex {
			fmt.Fprintf(&b, `{"anthropic_version":%s,"max_tokens":%d,"stream":true,`, str(provider.VertexAnthropicVersion), maxTokens)
		} else {
			fmt.Fprintf(&b, `{"model":%s,"max_tokens":%d,"stream":true,`, str(model), maxTokens)
		}
		if system != "" {
			fmt.Fprintf(&b, `"system":%s,`, str(system))
		}
		b.WriteString(`"messages":[`)
		for i, m := range messages {
			if i > 0 {
				b.WriteByte(',')
			}
			role := "user"
			if m.Assistant {
				role = "assistant"
			}
			fmt.Fprintf(&b, `{"role":%q,"content":[{"type":"text","text":%s}]}`, role, str(m.Text))
		}
	case provider.FamilyOpenAI:
		fmt.Fprintf(&b, `{"model":%s,"max_output_tokens":%d,"stream":true,"store":false,`, str(model), maxTokens)
		if system != "" {
			fmt.Fprintf(&b, `"instructions":%s,`, str(system))
		}
		b.WriteString(`"input":[`)
		for i, m := range messages {
			if i > 0 {
				b.WriteByte(',')
			}
			role, kind := "user", "input_text"
			if m.Assistant {
				role, kind = "assistant", "output_text"
			}
			fmt.Fprintf(&b, `{"role":%q,"content":[{"type":%q,"text":%s}]}`, role, kind, str(m.Text))
		}
	default:
		return Request{}, fmt.Errorf("project: unknown provider family %q", family)
	}
	b.WriteString(`]}`)
	if !json.Valid(b.Bytes()) {
		return Request{}, fmt.Errorf("project: a sampling request isn't JSON")
	}
	return Request{
		Request: provider.Request{Model: model, Body: b.Bytes(), Thread: "mcp-sampling"},
		Side:    true,
	}, nil
}
