package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// failure is what a family's adapter makes of a server that answers like this.
func failure(t *testing.T, family string, status int, body string) *Error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status == http.StatusOK {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	o := Options{BaseURL: srv.URL, APIKey: "sk-test"}
	var p Provider
	var err error
	if family == FamilyAnthropic {
		p, err = NewAnthropic(o)
	} else {
		p, err = NewOpenAI(o)
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.Stream(context.Background(), Request{Body: []byte(`{"stream":true}`)})
	if err == nil {
		defer s.Close()
		for err == nil {
			var ev StreamEvent
			if ev, err = s.Next(); err == nil && ev.Type == EventDone {
				return nil
			}
		}
	}
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("not a provider error: %v", err)
	}
	return e
}

func TestOverflowWordings(t *testing.T) {
	anthropicBody := func(typ, msg string) string {
		return `{"type":"error","error":{"type":"` + typ + `","message":"` + msg + `"}}`
	}
	openaiBody := func(code, msg string) string {
		return `{"error":{"type":"invalid_request_error","code":` + code + `,"message":"` + msg + `"}}`
	}
	cases := []struct {
		family, body string
		want         Kind
	}{
		{FamilyAnthropic, anthropicBody("invalid_request_error", "prompt is too long: 213462 tokens > 200000 maximum"), KindContextOverflow},
		{FamilyAnthropic, anthropicBody("invalid_request_error", "input length and `max_tokens` exceed context limit: 188240 + 21333 > 200000, decrease input length or `max_tokens` and try again"), KindContextOverflow},
		{FamilyAnthropic, anthropicBody("invalid_request_error", "Input is too long for requested model."), KindContextOverflow},
		{FamilyAnthropic, anthropicBody("model_context_window_exceeded", "no room"), KindContextOverflow},
		{FamilyAnthropic, anthropicBody("some_gateway_type", "Prompt is too long"), KindContextOverflow},
		{FamilyAnthropic, anthropicBody("invalid_request_error", "max_tokens: 999999 is more than this model can write"), KindInvalidRequest},
		{FamilyOpenAI, openaiBody(`"context_length_exceeded"`, "no"), KindContextOverflow},
		{FamilyOpenAI, openaiBody(`null`, "Your input exceeds the context window of this model. Please adjust your input and try again."), KindContextOverflow},
		{FamilyOpenAI, openaiBody(`null`, "This model's maximum context length is 128000 tokens. However, your messages resulted in 130000 tokens."), KindContextOverflow},
		{FamilyOpenAI, openaiBody(`"model_not_found"`, "no such model"), KindInvalidRequest},
		{FamilyOpenAI, openaiBody(`null`, "Unknown parameter: 'foo'."), KindInvalidRequest},
	}
	for _, c := range cases {
		if got := failure(t, c.family, http.StatusBadRequest, c.body); got.Kind != c.want {
			t.Errorf("%s %s: %s, want %s", c.family, c.body, got.Kind, c.want)
		}
	}
}

// A response that stopped for the context window with nothing in it is an overflow,
// which the session can compact and send again.
func TestFullContextWithNoAnswerIsAnOverflow(t *testing.T) {
	stream := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"model_context_window_exceeded"},"usage":{"output_tokens":1}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
		``,
	}, "\n")
	got := failure(t, FamilyAnthropic, http.StatusOK, stream)
	if got == nil || got.Kind != KindContextOverflow {
		t.Fatalf("got %v, want an overflow", got)
	}
}
