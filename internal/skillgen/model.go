package skillgen

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// Request is the one call: instructions, the trace as the model reads it, and the
// masked keyframes the person confirmed, if any.
type Request struct {
	System string
	User   []byte
	Images [][]byte // PNG or JPEG
}

// Model is the generator's model: one call, no tools, text back.
type Model interface {
	// Name is the model's, for the version's provenance.
	Name() string
	// TakesImages says whether keyframes can go with the call at all.
	TakesImages() bool
	// Generate makes the call. Usage is what the provider said the call used, when it
	// said, whether or not the answer is one Go takes.
	Generate(ctx context.Context, req Request) (answer string, usage *event.ModelUsage, err error)
}

// maxAnswer is the most text an answer may have: more is no plan.
const maxAnswer = 256 << 10

// maxTokens is the answer's limit, which a plan of MaxSteps steps fits in.
const maxTokens = 8000

// ProviderModel is a Model on one of omni's provider adapters. Its request body is
// built here, with no tools, and sent once: it goes through no session, so nothing
// stores it, and OpenAI is told not to store it either.
type ProviderModel struct {
	P     provider.Provider
	Model string
}

// Name is the model's.
func (m ProviderModel) Name() string { return m.Model }

// TakesImages is whether the model is known to take images.
func (m ProviderModel) TakesImages() bool { return provider.TakesImages(m.Model) }

// Body is the request body the call sends, exactly.
func (m ProviderModel) Body(req Request) ([]byte, error) {
	switch m.P.Family() {
	case provider.FamilyAnthropic:
		content := []map[string]any{{"type": "text", "text": string(req.User)}}
		for _, img := range req.Images {
			content = append(content, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": http.DetectContentType(img), "data": base64.StdEncoding.EncodeToString(img)}})
		}
		return json.Marshal(map[string]any{"model": m.Model, "max_tokens": maxTokens, "stream": true, "system": req.System,
			"messages": []map[string]any{{"role": "user", "content": content}}})
	case provider.FamilyOpenAI:
		content := []map[string]any{{"type": "input_text", "text": string(req.User)}}
		for _, img := range req.Images {
			content = append(content, map[string]any{"type": "input_image", "image_url": "data:" + http.DetectContentType(img) + ";base64," + base64.StdEncoding.EncodeToString(img)})
		}
		return json.Marshal(map[string]any{"model": m.Model, "max_output_tokens": maxTokens, "stream": true, "store": false, "instructions": req.System,
			"input": []map[string]any{{"role": "user", "content": content}}})
	}
	return nil, fmt.Errorf("the skill generator doesn't speak the %s API", m.P.Family())
}

// Generate makes the call and returns the answer's visible text. It is the one place
// outside a session's send that calls a provider: the body must never become a
// session's stored request, so the daemon holds it to the project's budget and charges
// its usage around it instead.
func (m ProviderModel) Generate(ctx context.Context, req Request) (string, *event.ModelUsage, error) {
	if len(req.Images) > 0 && !m.TakesImages() {
		return "", nil, fmt.Errorf("%s isn't known to take pictures", m.Model)
	}
	body, err := m.Body(req)
	if err != nil {
		return "", nil, err
	}
	s, err := m.P.Stream(ctx, provider.Request{Model: m.Model, Body: body})
	body = nil
	if err != nil {
		return "", nil, err
	}
	defer s.Close()
	var text strings.Builder
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			return "", nil, errors.New("the model's answer ended before it was done")
		}
		if err != nil {
			return "", nil, err
		}
		switch ev.Type {
		case provider.EventTextDelta:
			var d provider.TextDelta
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				return "", nil, err
			}
			if text.Len()+len(d.Text) > maxAnswer {
				return "", nil, errors.New("the model's answer is too long to be a plan")
			}
			text.WriteString(d.Text)
		case provider.EventToolCallStart:
			return "", nil, errors.New("the model asked for a tool, and the generator offers none")
		case provider.EventDone:
			var d provider.Done
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				return "", nil, err
			}
			u := d.Usage.ModelUsage
			if u.Model == "" {
				u.Model = m.Model
			}
			if u.Provider == "" {
				u.Provider = m.P.Family()
			}
			switch {
			case len(d.ToolCalls) > 0:
				return "", &u, errors.New("the model asked for a tool, and the generator offers none")
			case d.StopReason == provider.StopMaxTokens:
				return "", &u, errors.New("the model's answer was cut off")
			case d.StopReason != provider.StopEnd:
				return "", &u, fmt.Errorf("the model stopped: %s", d.StopReason)
			}
			return text.String(), &u, nil
		}
	}
}

// Parse reads an answer as a Proposal: one JSON object, alone or in one json code
// fence, with no field the shape doesn't have. Anything else is refused.
func Parse(answer string) (*Proposal, error) {
	s := strings.TrimSpace(answer)
	if rest, ok := strings.CutPrefix(s, "```json"); ok {
		if body, ok := strings.CutSuffix(strings.TrimSpace(rest), "```"); ok {
			s = strings.TrimSpace(body)
		}
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(s)))
	dec.DisallowUnknownFields()
	var p Proposal
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("%w: the answer isn't a plan in the generator's shape: %v", ErrRefused, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("%w: the answer has more than the plan in it", ErrRefused)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: the answer has more than the plan in it", ErrRefused)
	}
	return &p, nil
}
