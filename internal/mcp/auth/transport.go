package auth

import (
	"bytes"
	"errors"
	"io"
	"net/http"
)

// Wrap returns a RoundTripper for one server. This is the only place a credential
// is put on a request to a server, and it does that only for a request whose URL is
// the one bound. Anything else goes through bare, so a server that sends the
// transport somewhere new, or a file with a changed URL, gets nothing.
func (m *Manager) Wrap(rawURL string, base http.RoundTripper) http.RoundTripper {
	bound, err := Canonical(rawURL)
	if err != nil {
		return base
	}
	return &transport{m: m, bound: bound, base: base}
}

type transport struct {
	m     *Manager
	bound string
	base  http.RoundTripper
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if canon, err := Canonical(req.URL.String()); err != nil || canon != t.bound {
		return t.base.RoundTrip(req)
	}
	token, err := t.m.token(req.Context(), t.bound)
	if err != nil {
		closeBody(req)
		return nil, err
	}
	resp, err := t.send(req, token)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		discard(resp)
		if token.Empty() {
			return nil, t.m.noneBound(t.bound)
		}
		return t.again(req, token)
	case resp.StatusCode == http.StatusForbidden:
		c := parseChallenge(resp.Header.Values("WWW-Authenticate"))
		if c.err != "insufficient_scope" {
			break
		}
		discard(resp)
		if token.Empty() {
			return nil, t.m.noneBound(t.bound)
		}
		return nil, t.m.stepUp(t.bound, c.scopes)
	}
	return scrub(resp, token), nil
}

// again tries a refused request once more, if there is a fresher token to try it
// with. Once: this is the only retry in the package, so a server that refuses every
// token can't turn into a loop.
func (t *transport) again(req *http.Request, sent Secret) (*http.Response, error) {
	token, err := t.m.refused(req.Context(), t.bound, sent)
	if err != nil {
		return nil, err
	}
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return nil, errors.New("the server's sign-in had to be renewed, and this request can't be sent twice. Try it again")
		}
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.Body = body
	}
	resp, err := t.send(req, token)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		discard(resp)
		return nil, t.m.giveUp(t.bound)
	}
	return scrub(resp, token), nil
}

func (t *transport) send(req *http.Request, token Secret) (*http.Response, error) {
	if !token.Empty() {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+token.Reveal())
	}
	return t.base.RoundTrip(req)
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		req.Body.Close()
	}
}

func discard(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDocument))
	resp.Body.Close()
}

// scrub takes a token out of what a server sent back. A server has the token, so
// this can't stop it encoding one on purpose. What it does stop is the ordinary
// failure, a debug page or an error that quotes the request, carrying a token into
// a result or an error, which is a model's context and the session's log.
func scrub(resp *http.Response, token Secret) *http.Response {
	if token.Empty() {
		return resp
	}
	resp.Body = &scrubber{body: resp.Body, token: []byte(token.Reveal())}
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	return resp
}

var removedToken = []byte("[token removed]")

// scrubber replaces a token in a stream. It holds back only an ending that could be
// the start of the token, so a message on a live stream isn't kept waiting for more.
type scrubber struct {
	body  io.ReadCloser
	token []byte
	held  []byte
	out   []byte
	err   error
}

func (s *scrubber) Read(p []byte) (int, error) {
	buf := make([]byte, 32<<10)
	for len(s.out) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		n, err := s.body.Read(buf)
		s.held = append(s.held, buf[:n]...)
		s.err = err
		data := bytes.ReplaceAll(s.held, s.token, removedToken)
		keep := 0
		if err == nil {
			keep = partial(data, s.token)
		}
		s.out = append(s.out, data[:len(data)-keep]...)
		s.held = append(s.held[:0], data[len(data)-keep:]...)
	}
	n := copy(p, s.out)
	s.out = s.out[n:]
	return n, nil
}

func (s *scrubber) Close() error { return s.body.Close() }

// partial is how long the end of data is that matches the start of token.
func partial(data, token []byte) int {
	for k := min(len(token)-1, len(data)); k > 0; k-- {
		if bytes.HasSuffix(data, token[:k]) {
			return k
		}
	}
	return 0
}
