package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"time"
)

// Why names a failed model call in a word a client can act on. A client shows Plain's
// sentence, and uses the word to offer a button.
type Why string

const (
	WhyUnreachable   Why = "unreachable"    // the connection failed
	WhyDNS           Why = "dns"            // the name didn't resolve
	WhyTimeout       Why = "timeout"        // it took too long
	WhyBadKey        Why = "bad_key"        // the key was refused or has been revoked
	WhyOutOfCredit   Why = "out_of_credit"  // the account has nothing left to spend
	WhyRateLimited   Why = "rate_limited"   // too many requests
	WhyBusy          Why = "busy"           // the provider is overloaded
	WhyNoSuchModel   Why = "no_such_model"  // the provider doesn't have the model
	WhyProviderError Why = "provider_error" // the provider failed on its own side
	WhyOther         Why = "other"          // anything else
)

// Fix is what a person can do about a failure, if anything.
type Fix string

const (
	FixReplaceKey Fix = "replace_key" // a key that works
	FixAddCredit  Fix = "add_credit"  // credit on the account
	FixPickModel  Fix = "pick_model"  // another model
)

// Plain is a failed call in plain words.
type Plain struct {
	Why  Why
	Name string // the provider as a person knows it: "OpenRouter", or the host
	Host string
	Text string // one sentence or two, with what to do
	Fix  Fix
	// FixURL is where to add credit, for the providers omni knows. It is a constant
	// of omni's, never something a server sent.
	FixURL string
}

// brands are the hosts a person knows by a name, and where each takes credit.
var brands = map[string]struct{ name, credit string }{
	"openrouter.ai": {"OpenRouter", "https://openrouter.ai/settings/credits"},
	"anthropic.com": {"Anthropic", "https://console.anthropic.com/settings/billing"},
	"openai.com":    {"OpenAI", "https://platform.openai.com/settings/organization/billing"},
}

const thisComputer = "this computer"

// refused says nothing was listening. A failure read back from a log has only the words.
func refused(e *Error) bool {
	return errors.Is(e.Err, syscall.ECONNREFUSED) || strings.Contains(e.Message, "connection refused")
}

// HostName is where a call went, without the "api." a provider puts in front of its
// own name. A gateway at 127.0.0.1 is "this computer".
func HostName(host string) string {
	if host == "" {
		return ""
	}
	if isLoopback(host) {
		return thisComputer
	}
	if strings.Count(host, ".") > 1 {
		host = strings.TrimPrefix(host, "api.")
	}
	return host
}

// Plain says what went wrong in words a person can act on, and the model is the one
// the call asked for. retry is how long omni waits before it tries again, or zero if
// it won't. The error's own text is never quoted: it goes beside this, for support.
// ok is false for a failure that isn't one a person has anything to do about, such as
// a prompt that doesn't fit, which the loop handles by itself.
func (e *Error) Plain(model string, retry time.Duration) (p Plain, ok bool) {
	host := HostName(e.Host)
	if host == "" {
		host = "the model provider"
	}
	p = Plain{Why: WhyOther, Host: host, Name: host}
	known, branded := brands[host]
	if branded {
		p.Name = known.name
	}
	again := ""
	if retry > 0 {
		again = " omni will try again."
	}
	switch {
	case e.Kind == KindAuth:
		p.Why, p.Fix = WhyBadKey, FixReplaceKey
		p.Text = fmt.Sprintf("%s refused your key. It may be wrong, or it may have been turned off.", host)
	case e.Kind == KindQuota:
		p.Why, p.Fix = WhyOutOfCredit, FixAddCredit
		p.FixURL = known.credit
		p.Text = fmt.Sprintf("Your %s account is out of credit. Add some, then send your message again.", p.Name)
	case e.Kind == KindRateLimited:
		p.Why = WhyRateLimited
		if retry > 0 {
			p.Text = fmt.Sprintf("Too many requests to %s right now; omni will try again in %s.", host, roundWait(retry))
		} else {
			p.Text = fmt.Sprintf("Too many requests to %s right now. Wait a minute, then try again.", host)
		}
	case e.Kind == KindOverloaded:
		p.Why = WhyBusy
		p.Text = fmt.Sprintf("%s is too busy to answer right now.%s", host, orTry(again))
	case e.Kind == KindServer:
		p.Why = WhyProviderError
		p.Text = fmt.Sprintf("%s had a problem on its side.%s", host, orTry(again))
	case e.Kind == KindIdleTimeout, e.Kind == KindNetwork && timedOut(e):
		p.Why = WhyTimeout
		p.Text = fmt.Sprintf("%s took too long to answer.%s", host, orTry(again))
	case e.Kind == KindNetwork:
		p.Why = WhyUnreachable
		if dns(e) {
			p.Why = WhyDNS
		}
		p.Text = fmt.Sprintf("Can't reach %s. Check your internet connection.%s", host, again)
		// A service on this computer isn't reached over the internet, so the
		// connection isn't what to look at.
		if host == thisComputer {
			p.Text = "Can't reach the service on this computer. Check that it's running." + again
			if refused(e) {
				p.Text = "The service on this computer isn't running. Start it, then try again." + again
			}
		}
	case e.Kind == KindInvalidRequest && saysNoModel(e):
		p.Why, p.Fix = WhyNoSuchModel, FixPickModel
		if model != "" {
			p.Text = fmt.Sprintf("%s doesn't have the model %s. Choose another.", host, model)
		} else {
			p.Text = fmt.Sprintf("%s doesn't have that model. Choose another.", host)
		}
	case e.Kind == KindContextOverflow, e.Kind == KindCanceled, e.Kind == KindGatewayGone:
		return Plain{}, false
	default:
		p.Text = fmt.Sprintf("The call to %s didn't work.%s", host, orTry(again))
	}
	return p, true
}

func orTry(again string) string {
	if again != "" {
		return again
	}
	return " Try again in a moment."
}

func roundWait(d time.Duration) string {
	if d < time.Second {
		return "a moment"
	}
	if d >= time.Minute {
		return fmt.Sprintf("%d min", int((d+30*time.Second)/time.Minute))
	}
	return fmt.Sprintf("%ds", int((d+500*time.Millisecond)/time.Second))
}

func saysNoModel(e *Error) bool {
	if e.Code == "model_not_found" {
		return true
	}
	if e.Status != 404 {
		return false
	}
	return strings.Contains(strings.ToLower(e.Code+" "+e.Message), "model")
}

// timedOut walks the chain: a wrapper's own Timeout answers only for its direct cause.
func timedOut(e *Error) bool {
	for err := e.Err; err != nil; err = errors.Unwrap(err) {
		if n, ok := err.(interface{ Timeout() bool }); ok && n.Timeout() {
			return true
		}
	}
	return errors.Is(e.Err, context.DeadlineExceeded)
}

func dns(e *Error) bool {
	var d *net.DNSError
	if errors.As(e.Err, &d) {
		return true
	}
	// A failure read back from a log has only the words.
	return strings.Contains(e.Message, "no such host") || strings.Contains(e.Message, "lookup ")
}
