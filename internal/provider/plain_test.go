package provider

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A failed call says where it went and what to do, in words that need no knowledge of
// the API. The network is a fake, so no key or host is real.
func TestAFailedCallIsSaidInPlainWords(t *testing.T) {
	t.Parallel()
	reply := func(status int, body string) func(*http.Request) (*http.Response, error) {
		return func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	fail := func(err error) func(*http.Request) (*http.Response, error) {
		return func(r *http.Request) (*http.Response, error) { return nil, &urlError{r.URL.String(), err} }
	}
	cases := []struct {
		name    string
		send    func(*http.Request) (*http.Response, error)
		retry   time.Duration
		why     Why
		fix     Fix
		words   []string
		without []string
	}{
		{"no network", fail(&net.OpError{Op: "dial", Err: errors.New("network is unreachable")}), 0, WhyUnreachable, "", []string{"Can't reach openrouter.ai. Check your internet connection."}, []string{"anthropic", "dial"}},
		{"no such host", fail(&net.DNSError{Err: "no such host", Name: "openrouter.ai", IsNotFound: true}), 0, WhyDNS, "", []string{"Can't reach openrouter.ai."}, []string{"lookup"}},
		{"too slow", fail(timeoutError{}), 0, WhyTimeout, "", []string{"openrouter.ai took too long to answer."}, nil},
		{"bad key", reply(401, `{"error":{"type":"authentication_error","message":"User not found."}}`), 0, WhyBadKey, FixReplaceKey, []string{"openrouter.ai refused your key."}, []string{"anthropic", "authentication_error", "401"}},
		{"out of credit", reply(402, `{"error":{"message":"Insufficient credits"}}`), 0, WhyOutOfCredit, FixAddCredit, []string{"Your OpenRouter account is out of credit."}, nil},
		{"rate limited, retrying", reply(429, `{"error":{"type":"rate_limit_error","message":"slow down"}}`), 5 * time.Second, WhyRateLimited, "", []string{"Too many requests to openrouter.ai right now; omni will try again in 5s."}, nil},
		{"rate limited, giving up", reply(429, `{}`), 0, WhyRateLimited, "", []string{"Wait a minute, then try again."}, []string{"omni will try again"}},
		{"no such model", reply(404, `{"error":{"message":"No endpoints found for the model"}}`), 0, WhyNoSuchModel, FixPickModel, []string{"openrouter.ai doesn't have the model x/y."}, nil},
		{"provider down", reply(502, `{}`), time.Second, WhyProviderError, "", []string{"openrouter.ai had a problem on its side. omni will try again."}, nil},
		{"overloaded", reply(529, `{}`), 0, WhyBusy, "", []string{"too busy"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p, err := NewAnthropic(Options{BaseURL: "https://openrouter.ai/api", APIKey: probeKey, HTTPClient: &http.Client{Transport: roundTrip(c.send)}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.Stream(context.Background(), Request{Model: "x/y", Body: []byte(`{"model":"x/y","stream":true}`)})
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("%v", err)
			}
			got, ok := e.Plain("x/y", c.retry)
			if !ok || got.Why != c.why || got.Fix != c.fix {
				t.Fatalf("%+v %v for %v", got, ok, e)
			}
			if e.Host != "openrouter.ai" {
				t.Errorf("host %q", e.Host)
			}
			for _, w := range c.words {
				if !strings.Contains(got.Text, w) {
					t.Errorf("%q lacks %q", got.Text, w)
				}
			}
			for _, w := range c.without {
				if strings.Contains(got.Text, w) {
					t.Errorf("%q has %q", got.Text, w)
				}
			}
			if c.fix == FixAddCredit && !strings.HasPrefix(got.FixURL, "https://openrouter.ai/") {
				t.Errorf("credit link %q", got.FixURL)
			}
		})
	}
}

// The API's shape isn't where a call went: a gateway on the Anthropic shape is named
// for its host, and a call that went nowhere in particular is not named for either.
func TestAFailureNamesTheHostNotTheShape(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]string{"api.anthropic.com": "anthropic.com", "gateway.acme.example": "gateway.acme.example", "127.0.0.1": "this computer", "": ""} {
		if got := HostName(host); got != want {
			t.Errorf("%q is %q", host, got)
		}
	}
	e := &Error{Family: FamilyAnthropic, Kind: KindAuth}
	p, _ := e.Plain("", 0)
	if strings.Contains(p.Text, "anthropic") || !strings.Contains(p.Text, "the model provider") {
		t.Errorf("%q", p.Text)
	}
	// A prompt that doesn't fit is the loop's to handle, not the person's.
	if _, ok := (&Error{Kind: KindContextOverflow}).Plain("", 0); ok {
		t.Error("an overflow was put to the person")
	}
}

type urlError struct {
	url string
	err error
}

func (e *urlError) Error() string { return "Post " + e.url + ": " + e.err.Error() }
func (e *urlError) Unwrap() error { return e.err }

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// The internet isn't the thing to check when the service runs on this computer.
func TestPlainSaysAServiceOnThisComputerIsNotRunning(t *testing.T) {
	down := &Error{Kind: KindNetwork, Host: "127.0.0.1", Err: &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}}
	for name, c := range map[string]struct {
		err  *Error
		want string
	}{
		"refused":          {down, "The service on this computer isn't running. Start it, then try again."},
		"read from a log":  {&Error{Kind: KindNetwork, Host: "localhost", Message: "dial tcp [::1]:9: connect: connection refused"}, "The service on this computer isn't running. Start it, then try again."},
		"dropped half way": {&Error{Kind: KindNetwork, Host: "127.0.0.1", Message: "connection reset by peer"}, "Can't reach the service on this computer. Check that it's running."},
	} {
		p, ok := c.err.Plain("m", 0)
		if !ok || p.Text != c.want || p.Why != WhyUnreachable {
			t.Errorf("%s: %q %q", name, p.Why, p.Text)
		}
	}
}
