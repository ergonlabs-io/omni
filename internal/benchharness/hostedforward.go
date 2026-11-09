package benchharness

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
)

// keyedForward is the last hop to a hosted model, on this machine. omni's proxy and
// recorder sit in front of it, so the record holds each request as the harness sent
// it and each response after this hop has taken any key out of it. It puts the key on
// the request as it leaves, and nothing from a container can set, change or see it.
//
// It does only that. The gate has already limited what may be asked for, and the
// proxy has already recorded it.
type keyedForward struct {
	proxy *httputil.ReverseProxy
}

func newKeyedForward(target *url.URL, key Secret, client *http.Client) *keyedForward {
	rp := &httputil.ReverseProxy{
		FlushInterval: -1, // a stream goes through as it arrives
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			h := pr.Out.Header
			for _, name := range []string{"Authorization", "Proxy-Authorization", "X-Api-Key", "Cookie", "Origin", "Referer"} {
				h.Del(name)
			}
			h.Set("Authorization", "Bearer "+key.Reveal())
			pr.Out.URL.RawQuery = "" // a credential could ride in a query, and no model call has one
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Body = &scrubReader{src: resp.Body, key: []byte(key)}
			resp.ContentLength = -1
			resp.Header.Del("Content-Length")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, key.Scrub("model unreachable: "+err.Error()))
		},
	}
	if client != nil {
		rp.Transport = client.Transport
	}
	return &keyedForward{proxy: rp}
}

// ServeHTTP implements [http.Handler].
func (f *keyedForward) ServeHTTP(w http.ResponseWriter, r *http.Request) { f.proxy.ServeHTTP(w, r) }

// scrubReader replaces the key with "[redacted]" in a stream, holding back only a
// tail that could be the start of one, so a key split across reads is still caught
// and an event that ends in anything else isn't delayed.
type scrubReader struct {
	src  io.ReadCloser
	key  []byte
	hold []byte // the tail of earlier input that might begin the key
	out  []byte // scrubbed bytes not yet read
	done bool
}

func (s *scrubReader) Read(p []byte) (int, error) {
	for len(s.out) == 0 {
		if s.done {
			return 0, io.EOF
		}
		buf := make([]byte, 32<<10)
		n, err := s.src.Read(buf)
		data := append(s.hold, buf[:n]...)
		s.hold = nil
		data = bytes.ReplaceAll(data, s.key, []byte(redacted))
		if err != nil {
			s.done = true
			s.out = data
			if !errors.Is(err, io.EOF) {
				return s.drain(p, err)
			}
			continue
		}
		if k := keyPrefixAtEnd(data, s.key); k > 0 {
			s.hold = append([]byte(nil), data[len(data)-k:]...)
			data = data[:len(data)-k]
		}
		s.out = data
	}
	return s.drain(p, nil)
}

func (s *scrubReader) drain(p []byte, err error) (int, error) {
	n := copy(p, s.out)
	s.out = s.out[n:]
	if len(s.out) > 0 {
		return n, nil
	}
	return n, err
}

// keyPrefixAtEnd is the length of the longest proper prefix of key that data ends with.
func keyPrefixAtEnd(data, key []byte) int {
	for k := min(len(key)-1, len(data)); k > 0; k-- {
		if bytes.HasSuffix(data, key[:k]) {
			return k
		}
	}
	return 0
}

func (s *scrubReader) Close() error { return s.src.Close() }
