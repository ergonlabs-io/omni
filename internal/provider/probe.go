package provider

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/clientcert"
	"github.com/ergonlabs-io/omni/internal/config"
)

// ProbeOutcome says what one look at a gateway found. Status has the HTTP status if
// that matters. A client reads words the daemon writes from this, never a server's.
type ProbeOutcome string

const (
	ProbeOK          ProbeOutcome = "ok"
	ProbeUnreachable ProbeOutcome = "unreachable"    // no such host, or nothing answering
	ProbeTimeout     ProbeOutcome = "timeout"        // it took too long
	ProbeCertificate ProbeOutcome = "untrusted_cert" // this machine doesn't trust its certificate
	ProbeClientCert  ProbeOutcome = "client_cert"    // it wants a client certificate, or refused ours
	// ProbeClientCertFile is a client certificate omni was to present and couldn't
	// read. Detail says why, in clientcert's words.
	ProbeClientCertFile ProbeOutcome = "client_cert_unreadable"
	ProbeNotFound       ProbeOutcome = "not_found"     // nothing at that URL
	ProbeRedirected     ProbeOutcome = "redirected"    // it sent us somewhere else
	ProbeWrongStyle     ProbeOutcome = "wrong_style"   // it answers, and not in this API's shape
	ProbeBadKey         ProbeOutcome = "bad_key"       // the key was refused
	ProbeKeyHelper      ProbeOutcome = "key_helper"    // the helper gave no key
	ProbeBilling        ProbeOutcome = "billing"       // out of credit
	ProbeBusy           ProbeOutcome = "busy"          // too fast, or too loaded
	ProbeNoModels       ProbeOutcome = "no_models"     // it lists none, and none was named
	ProbeNoSuchModel    ProbeOutcome = "no_such_model" // it doesn't have that model
	ProbeServerError    ProbeOutcome = "server_error"  // it failed
	ProbeUnknown        ProbeOutcome = "unknown"       // a failure with no plainer name
)

// probeTokens is the size of the test call's answer. OpenAI's API refuses under 16.
const (
	probeAnthropicTokens = 1
	probeOpenAITokens    = 16
)

// maxProbeList bounds what's read of a list of models.
const maxProbeList = 8 << 20

// minKeyPart is how short a piece of a key can be and still be taken for one. Shorter
// than this, a name like gpt-4 could turn up in a key by chance.
const minKeyPart = 8

// ProbeResult is what Probe found.
type ProbeResult struct {
	Outcome ProbeOutcome
	Status  int      // the HTTP status behind Outcome, if any
	Model   string   // the model the call was made with
	Models  []string // what the gateway listed that can be a model's name
	// Prices are what OpenRouter's list says each of those costs. Other lists have none.
	Prices map[string]ModelPrice
	// Images says which of them OpenRouter's list says can be shown pictures and which
	// can't. A model it says nothing about isn't in it.
	Images map[string]bool
	Listed bool // it answered a list of models, even an empty one
	// Detail is keyhelper's words for why it gave no key, or clientcert's for why it
	// couldn't read a client certificate. It holds no key or file's contents. Nothing
	// a server sent is ever here, as an error body can repeat what it was sent.
	Detail string
}

// ModelPrice is a model's list price in US dollars per million tokens. A nil cache
// price is one the list didn't give.
type ModelPrice struct {
	Input, Output         float64
	CacheRead, CacheWrite *float64
	// Alias is the dated name a reply may give the model by, if the list has one.
	Alias string
}

// Probe asks an API what models it has, then makes one small call: GET /v1/models,
// and a POST of one short message, the second on model if it's set and otherwise on
// the first listed. ctx bounds both. It doesn't follow a redirect, which would carry
// the key somewhere else, and it reads nothing a server says into its result but
// model names. A name has to be one a person could have typed, and can't hold the key
// the request went out with: a server that echoes what it was sent would otherwise
// put it in every list of models a client sees.
func Probe(ctx context.Context, p Provider, model string) ProbeResult {
	c := transportOf(p)
	if c == nil {
		return ProbeResult{Outcome: ProbeUnknown}
	}
	got := ProbeResult{Model: model}
	keyed, err := c.withKey(ctx)
	if err != nil {
		var e *Error
		got.Outcome = ProbeKeyHelper
		if errors.As(err, &e) && e.Kind == KindCanceled {
			got.Detail = "took too long"
		} else if e != nil {
			got.Detail = e.Message
		}
		return got
	}
	if stop := keyed.probeList(ctx, &got); stop {
		return got
	}
	if got.Model == "" && len(got.Models) > 0 {
		got.Model = got.Models[0]
	}
	if got.Model == "" {
		got.Outcome = ProbeNoModels
		return got
	}
	keyed.probeCall(ctx, p, &got)
	return got
}

// probeList fills in what GET /v1/models says, and reports true if that settles it.
func (c *client) probeList(ctx context.Context, got *ProbeResult) (stop bool) {
	if c.noList {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/models", nil)
	if err != nil {
		got.Outcome = ProbeNotFound
		return true
	}
	req.Header = c.headers.Clone()
	req.Header.Set("Accept", "application/json")
	req.Header.Del("Content-Type")
	// OpenRouter answers Anthropic's version header with a page of other names for a few
	// of its models, and its whole list without it.
	openRouter := strings.EqualFold(req.URL.Hostname(), "openrouter.ai")
	if openRouter {
		req.Header.Del("anthropic-version")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		got.Outcome = transportOutcome(ctx, err)
		got.Detail = clientCertWords(err)
		return true
	}
	defer resp.Body.Close()
	got.Status = resp.StatusCode
	// A list is optional, and some gateways keep it from a key that can call a model, so
	// only a model to try gets past a 403 or a failure here.
	optional := got.Model != ""
	switch s := resp.StatusCode; {
	case s == http.StatusOK:
		var list struct {
			Data []struct {
				ID           string          `json:"id"`
				Parameters   json.RawMessage `json:"supported_parameters"`
				Pricing      json.RawMessage `json:"pricing"`
				Canonical    string          `json:"canonical_slug"`
				Architecture json.RawMessage `json:"architecture"`
			} `json:"data"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, maxProbeList)).Decode(&list) == nil && list.Data != nil {
			got.Listed = true
			seen := make(map[string]bool, len(list.Data))
			for _, m := range list.Data {
				if !seen[m.ID] && config.ValidModelName(m.ID) && !holdsKey(m.ID, c.secret) && !(openRouter && cantUseTools(m.Parameters)) {
					got.Models = append(got.Models, m.ID)
					if price, ok := openRouterPrice(m.Pricing); ok && openRouter {
						if m.Canonical != m.ID && config.ValidModelName(m.Canonical) && !holdsKey(m.Canonical, c.secret) {
							price.Alias = m.Canonical
						}
						if got.Prices == nil {
							got.Prices = map[string]ModelPrice{}
						}
						got.Prices[m.ID] = price
					}
					if takes, ok := openRouterImages(m.Architecture); ok && openRouter {
						if got.Images == nil {
							got.Images = map[string]bool{}
						}
						got.Images[m.ID] = takes
					}
				}
				seen[m.ID] = true
			}
		}
		return false
	case s >= 300 && s < 400:
		got.Outcome = ProbeRedirected
	case s == 401:
		got.Outcome = ProbeBadKey
	case s == 402:
		got.Outcome = ProbeBilling
	case s == 403:
		return false
	case s == 429:
		got.Outcome = ProbeBusy
	case s >= 500 && s != 501:
		if optional {
			return false
		}
		got.Outcome = ProbeServerError
	default:
		// Many gateways have no list, which is why a call follows.
		return false
	}
	return true
}

// openRouterImages reads whether OpenRouter's list says a model takes pictures as
// input. It says nothing about one that doesn't list its inputs.
func openRouterImages(architecture json.RawMessage) (takes, said bool) {
	var a struct {
		Inputs []string `json:"input_modalities"`
	}
	if json.Unmarshal(architecture, &a) != nil || len(a.Inputs) == 0 {
		return false, false
	}
	return slices.Contains(a.Inputs, "image"), true
}

// openRouterPrice reads OpenRouter's price of one token, written as a string, as dollars
// per million. A model whose price it doesn't fix, which it says as -1, has none here.
func openRouterPrice(pricing json.RawMessage) (ModelPrice, bool) {
	var said struct {
		Prompt     string `json:"prompt"`
		Completion string `json:"completion"`
		CacheRead  string `json:"input_cache_read"`
		CacheWrite string `json:"input_cache_write"`
	}
	if json.Unmarshal(pricing, &said) != nil {
		return ModelPrice{}, false
	}
	million := func(each string) (float64, bool) {
		n, err := strconv.ParseFloat(each, 64)
		n *= 1e6
		return n, err == nil && n >= 0 && n <= math.MaxInt32
	}
	in, inOK := million(said.Prompt)
	out, outOK := million(said.Completion)
	price := ModelPrice{Input: in, Output: out}
	if n, ok := million(said.CacheRead); ok {
		price.CacheRead = &n
	}
	if n, ok := million(said.CacheWrite); ok {
		price.CacheWrite = &n
	}
	return price, inOK && outOK
}

// cantUseTools reports a model that says what it takes and doesn't list tools, which
// omni's sessions can't work without. One that doesn't say is left in.
func cantUseTools(parameters json.RawMessage) bool {
	var takes []string
	return json.Unmarshal(parameters, &takes) == nil && takes != nil && !slices.Contains(takes, "tools")
}

// holdsKey reports whether a name a server sent shares any run of minKeyPart characters
// with the key, whatever else is round it. A shorter key is caught only whole.
func holdsKey(name, key string) bool {
	if key == "" {
		return false
	}
	if len(key) < minKeyPart {
		return strings.Contains(name, key)
	}
	for i := 0; i+minKeyPart <= len(key); i++ {
		if strings.Contains(name, key[i:i+minKeyPart]) {
			return true
		}
	}
	return false
}

// probeCall makes the small call. One event back is enough to say it worked.
func (c *client) probeCall(ctx context.Context, p Provider, got *ProbeResult) {
	body, err := probeBody(p.Family(), got.Model)
	if err != nil {
		got.Outcome = ProbeUnknown
		return
	}
	s, err := p.Stream(ctx, Request{Model: got.Model, Body: body})
	if err == nil {
		defer s.Close()
		if _, err = s.Next(); err == nil || errors.Is(err, io.EOF) {
			got.Outcome, got.Status = ProbeOK, http.StatusOK
			return
		}
	}
	var e *Error
	if !errors.As(err, &e) {
		got.Outcome = ProbeUnknown
		return
	}
	got.Status = e.Status
	got.Outcome = callOutcome(ctx, e, got.Listed)
	got.Detail = clientCertWords(e)
}

// clientCertWords are clientcert's words for why the client certificate couldn't be
// read, if that's what err is. They name files and never hold what's in them.
func clientCertWords(err error) string {
	var ce *clientcert.Error
	if errors.As(err, &ce) {
		return ce.Message
	}
	return ""
}

func callOutcome(ctx context.Context, e *Error, listed bool) ProbeOutcome {
	switch e.Kind {
	case KindAuth:
		return ProbeBadKey
	case KindQuota:
		return ProbeBilling
	case KindRateLimited, KindOverloaded:
		return ProbeBusy
	case KindServer:
		return ProbeServerError
	case KindNetwork, KindIdleTimeout, KindCanceled:
		return transportOutcome(ctx, e)
	case KindProtocol, KindStreamTruncated, KindEmptyResponse:
		return ProbeWrongStyle
	}
	switch {
	case e.Status >= 300 && e.Status < 400:
		return ProbeRedirected
	case e.Status == 404 && strings.Contains(strings.ToLower(e.Code+" "+e.Message), "model"):
		return ProbeNoSuchModel // an API's own error about the model, so the path was right
	case e.Status == 404 && listed:
		return ProbeWrongStyle
	case e.Status == 404:
		return ProbeNotFound
	case strings.Contains(strings.ToLower(e.Code+" "+e.Message), "model"):
		return ProbeNoSuchModel
	case e.Status == 400 || e.Status == 405 || e.Status == 415 || e.Status == 422:
		return ProbeWrongStyle
	}
	return ProbeUnknown
}

// transportOutcome names a failure to get an answer at all. A verification failure
// and a refused client certificate are told apart from the rest because neither is
// a matter of a wrong URL, and neither can be fixed from omni's settings.
func transportOutcome(ctx context.Context, err error) ProbeOutcome {
	var unknownCA x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verify *tls.CertificateVerificationError
	var alert tls.AlertError
	var remote *net.OpError
	var unreadable *clientcert.Error
	switch {
	case errors.As(err, &unreadable):
		return ProbeClientCertFile
	case errors.As(err, &unknownCA), errors.As(err, &hostname), errors.As(err, &invalid), errors.As(err, &verify):
		return ProbeCertificate
	case ctx.Err() != nil, errors.Is(err, context.DeadlineExceeded):
		return ProbeTimeout
	case errors.As(err, &alert):
		return alertText(alert.Error())
	case errors.As(err, &remote) && strings.Contains(remote.Err.Error(), "tls: "):
		return alertText(remote.Err.Error())
	case strings.Contains(err.Error(), "remote error: tls: "):
		return alertText(err.Error())
	}
	return ProbeUnreachable
}

// clientCertAlerts are the alerts a server sends about a client's certificate. Under
// TLS 1.3 one arrives after the client thinks the handshake is done, as a remote error
// on the first read. A failure to verify the server's own certificate is found here,
// and is never an alert from the other end.
var clientCertAlerts = []string{
	"certificate required", "bad certificate", "handshake failure", "unknown certificate authority",
	"certificate unknown", "certificate expired", "certificate revoked", "unsupported certificate",
}

// alertText reads a TLS alert, which net/http wraps in a plain error when it comes
// from the other end.
func alertText(text string) ProbeOutcome {
	for _, alert := range clientCertAlerts {
		if strings.Contains(text, alert) {
			return ProbeClientCert
		}
	}
	return ProbeUnreachable
}

func probeBody(family, model string) ([]byte, error) {
	switch family {
	case FamilyAnthropic:
		return json.Marshal(map[string]any{
			"model": model, "max_tokens": probeAnthropicTokens, "stream": true,
			"messages": []map[string]string{{"role": "user", "content": "Say ok."}},
		})
	case FamilyAnthropicVertex:
		return json.Marshal(map[string]any{
			"anthropic_version": VertexAnthropicVersion, "max_tokens": probeAnthropicTokens, "stream": true,
			"messages": []map[string]string{{"role": "user", "content": "Say ok."}},
		})
	case FamilyOpenAI:
		return json.Marshal(map[string]any{
			"model": model, "input": "Say ok.", "max_output_tokens": probeOpenAITokens, "stream": true, "store": false,
		})
	}
	return nil, fmt.Errorf("provider: unknown family %q", family)
}

func transportOf(p Provider) *client {
	switch a := p.(type) {
	case *Anthropic:
		return a.c
	case *AnthropicVertex:
		return a.c
	case *OpenAI:
		return a.c
	}
	return nil
}

// ListResult is what List found. Outcome is ProbeOK when the API answered a list, and
// when it has no list to give, which Listed false says: a list is optional, and its
// absence is no failure.
type ListResult struct {
	Outcome ProbeOutcome
	Status  int                   // the HTTP status behind Outcome, if any
	Models  []string              // what it listed that can be a model's name, in its order
	Prices  map[string]ModelPrice // as ProbeResult's
	Images  map[string]bool       // as ProbeResult's
	Listed  bool                  // it answered a list of models, even an empty one
	// Detail is as ProbeResult's: keyhelper's or clientcert's words, never a server's.
	Detail string
}

// List asks an API what models it has, with one GET /v1/models and no model call, so
// it costs nothing but the request. ctx bounds it. What it keeps of the answer is what
// Probe keeps: names a person could have typed that don't hold the key.
func List(ctx context.Context, p Provider) ListResult {
	c := transportOf(p)
	if c == nil {
		return ListResult{Outcome: ProbeUnknown}
	}
	if c.noList {
		// Nothing to ask, so no key is fetched for it either.
		return ListResult{Outcome: ProbeOK}
	}
	keyed, err := c.withKey(ctx)
	if err != nil {
		got := ListResult{Outcome: ProbeKeyHelper}
		var e *Error
		if errors.As(err, &e) && e.Kind == KindCanceled {
			got.Detail = "took too long"
		} else if e != nil {
			got.Detail = e.Message
		}
		return got
	}
	var found ProbeResult
	if stop := keyed.probeList(ctx, &found); stop {
		return ListResult{Outcome: found.Outcome, Status: found.Status, Detail: found.Detail}
	}
	// Anything else, a 403 included, is an API with no list for this key, which some
	// gateways keep from a key that can still call a model.
	return ListResult{Outcome: ProbeOK, Status: found.Status, Models: found.Models, Prices: found.Prices, Images: found.Images, Listed: found.Listed}
}
