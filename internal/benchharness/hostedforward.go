package benchharness

import (
	"bytes"
	"encoding/json"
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
// With an upstream named, it also tells a router (OpenRouter) to serve the call
// from that one provider and no other, so runs are comparable and priced alike. The
// record doesn't show this field: the campaign's pins name the upstream.
//
// It does only that. The gate has already limited what may be asked for, and the
// proxy has already recorded it.
type keyedForward struct {
	proxy *httputil.ReverseProxy
	pin   string
}

func newKeyedForward(target *url.URL, key Secret, pin string, client *http.Client) *keyedForward {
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
	return &keyedForward{proxy: rp, pin: pin}
}

// ServeHTTP implements [http.Handler].
func (f *keyedForward) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.pin != "" && r.Method == http.MethodPost {
		if err := pinUpstream(r, f.pin); err != nil {
			// Sending it unpinned could cost more than the run was cleared for.
			http.Error(w, "can't pin the upstream: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	f.proxy.ServeHTTP(w, r)
}

// pinUpstream sets the request's OpenRouter provider routing, replacing any it had.
func pinUpstream(r *http.Request, upstream string) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return errors.New("the request isn't a JSON object")
	}
	body["provider"], err = json.Marshal(map[string]any{"order": []string{upstream}, "allow_fallbacks": false})
	if err != nil {
		return err
	}
	if raw, err = json.Marshal(body); err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	return nil
}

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
