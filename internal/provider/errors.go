package provider

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Kind classifies a failed model call.
type Kind string

const (
	KindAuth              Kind = "auth"                // the credential was refused
	KindQuota             Kind = "quota"               // out of credit, not merely too fast
	KindRateLimited       Kind = "rate_limited"        // too fast; see RetryAt
	KindOverloaded        Kind = "overloaded"          // the provider is shedding load
	KindServer            Kind = "server"              // the provider failed
	KindInvalidRequest    Kind = "invalid_request"     // the body was refused
	KindContextOverflow   Kind = "context_overflow"    // the prompt doesn't fit
	KindNetwork           Kind = "network"             // the connection failed
	KindIdleTimeout       Kind = "idle_timeout"        // nothing arrived in time
	KindStreamTruncated   Kind = "stream_truncated"    // ended with no terminal event
	KindTruncatedToolCall Kind = "truncated_tool_call" // a call was cut off, not by the output limit: that is a Done with CutCalls
	KindEmptyResponse     Kind = "empty_response"      // finished with nothing in it
	KindProtocol          Kind = "protocol"            // not the stream we expect
	KindCanceled          Kind = "canceled"            // the caller gave up
	KindGatewayGone       Kind = "gateway_gone"        // nothing was sent: see OnGateway
	KindUnknown           Kind = "unknown"             // a failure we can't classify
)

// Error is every failure a Provider or Stream returns, other than io.EOF.
type Error struct {
	Family    string
	Host      string // where the call went, such as openrouter.ai: the family is only the API's shape
	Kind      Kind
	Status    int       // HTTP status, 0 if the failure came mid-stream
	Code      string    // the provider's own code, if it gave one
	Message   string    // never contains the credential
	RequestID string    // quote it to the provider's support
	RetryAt   time.Time // zero if the provider named no time
	// Usage is what the attempt had consumed when it failed. Failed attempts
	// cost money too, so a ledger needs this. Nil if nothing was reported.
	Usage *Usage
	Err   error // the underlying cause, if any
	// NewKey says a key that changes was refused, so the next attempt has another.
	NewKey bool
}

func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s", e.Family, e.Kind)
	if e.Status != 0 {
		fmt.Fprintf(&b, " (HTTP %d)", e.Status)
	}
	if e.Code != "" {
		fmt.Fprintf(&b, " [%s]", e.Code)
	}
	if e.Message != "" {
		fmt.Fprintf(&b, ": %s", e.Message)
	}
	if e.RequestID != "" {
		fmt.Fprintf(&b, " (request %s)", e.RequestID)
	}
	return b.String()
}

func (e *Error) Unwrap() error { return e.Err }

// Retryable reports whether sending the same request again could succeed.
// Adapters never retry: this is for the caller's retry policy, which also has
// to log each attempt. Resending is always safe for tools, because a failed
// stream never surfaces a tool call as ready to run.
func (e *Error) Retryable() bool {
	if e.NewKey {
		return true
	}
	switch e.Kind {
	case KindRateLimited, KindOverloaded, KindServer, KindNetwork, KindIdleTimeout,
		KindStreamTruncated, KindTruncatedToolCall, KindEmptyResponse:
		return true
	}
	return false
}

// statusKind classifies by HTTP status, for a response with no code we know.
func statusKind(status int) Kind {
	switch {
	case status == 401 || status == 403:
		return KindAuth
	case status == 402:
		return KindQuota
	case status == 413:
		return KindContextOverflow
	case status == 429:
		return KindRateLimited
	case status == 503 || status == 529:
		return KindOverloaded
	case status >= 500:
		return KindServer
	case status >= 400:
		return KindInvalidRequest
	}
	return KindUnknown
}

// contextStop is the stop reason, or error code, of a model that ran out of its context
// window.
const contextStop = "model_context_window_exceeded"

// overflowWordings are how providers and gateways say a prompt doesn't fit, in lower
// case.
var overflowWordings = []string{
	"prompt is too long",         // Anthropic
	"exceed context limit",       // Anthropic: input length and max_tokens together
	"input is too long",          // Anthropic on Bedrock and Vertex
	"exceeds the context window", // OpenAI Responses
	"maximum context length",     // OpenAI, and servers that copy it
	"context_length_exceeded",    // a gateway quoting OpenAI's code
	contextStop,
}

func saysOverflow(message string) bool {
	message = strings.ToLower(message)
	return slices.ContainsFunc(overflowWordings, func(w string) bool { return strings.Contains(message, w) })
}

// anthropicKind classifies an Anthropic error type. The result is empty for a
// type it doesn't know.
func anthropicKind(code, message string) Kind {
	switch code {
	case "invalid_request_error":
		if saysOverflow(message) {
			return KindContextOverflow
		}
		return KindInvalidRequest
	case "not_found_error":
		return KindInvalidRequest
	case "request_too_large", contextStop:
		return KindContextOverflow
	case "authentication_error", "permission_error":
		return KindAuth
	case "billing_error":
		return KindQuota
	case "rate_limit_error":
		return KindRateLimited
	case "overloaded_error":
		return KindOverloaded
	case "api_error", "timeout_error":
		return KindServer
	}
	if saysOverflow(message) {
		return KindContextOverflow // a gateway with codes of its own
	}
	return ""
}

// openaiKind classifies an OpenAI error code. The result is empty for a code
// it doesn't know.
func openaiKind(code, message string) Kind {
	switch code {
	case "context_length_exceeded", contextStop:
		return KindContextOverflow
	case "insufficient_quota":
		return KindQuota
	case "rate_limit_exceeded":
		return KindRateLimited
	case "server_is_overloaded", "slow_down":
		return KindOverloaded
	case "server_error":
		return KindServer
	case "invalid_api_key":
		return KindAuth
	case "model_not_found":
		return KindInvalidRequest
	case "invalid_prompt", "invalid_request_error":
		if saysOverflow(message) {
			return KindContextOverflow
		}
		return KindInvalidRequest
	}
	if saysOverflow(message) {
		return KindContextOverflow
	}
	return ""
}
