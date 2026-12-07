package egress

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// goHello is the first flight Go's own TLS client sends for name, captured, never
// sent anywhere.
func goHello(t *testing.T, name string) []byte {
	t.Helper()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() {
		c := tls.Client(a, &tls.Config{ServerName: name, InsecureSkipVerify: name == ""})
		_ = c.Handshake()
	}()
	_ = b.SetReadDeadline(time.Now().Add(5 * time.Second))
	var hdr [5]byte
	if _, err := io.ReadFull(b, hdr[:]); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, binary.BigEndian.Uint16(hdr[3:]))
	if _, err := io.ReadFull(b, body); err != nil {
		t.Fatal(err)
	}
	return append(hdr[:], body...)
}

// ext is one extension, for a hello built by hand.
type ext struct {
	typ  uint16
	data []byte
}

func sni(names ...string) []byte {
	var list []byte
	for _, n := range names {
		list = append(list, serverNameHost)
		list = binary.BigEndian.AppendUint16(list, uint16(len(n)))
		list = append(list, n...)
	}
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(list))), list...)
}

// built is a ClientHello with exts, in one record.
func built(exts ...ext) []byte {
	body := []byte{3, 3}
	body = append(body, make([]byte, 32)...) // random
	body = append(body, 0)                   // no session id
	body = append(body, 0, 2, 0x13, 0x01)    // one cipher suite
	body = append(body, 1, 0)                // null compression
	var e []byte
	for _, x := range exts {
		e = binary.BigEndian.AppendUint16(e, x.typ)
		e = binary.BigEndian.AppendUint16(e, uint16(len(x.data)))
		e = append(e, x.data...)
	}
	body = binary.BigEndian.AppendUint16(body, uint16(len(e)))
	body = append(body, e...)
	msg := []byte{handshakeHello, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}
	msg = append(msg, body...)
	return record(msg)
}

func record(b []byte) []byte {
	return append([]byte{recordHandshake, 3, 1, byte(len(b) >> 8), byte(len(b))}, b...)
}

// split puts a one-record hello into records of at most n bytes each.
func split(rec []byte, n int) []byte {
	var out []byte
	for msg := rec[5:]; len(msg) > 0; {
		k := min(n, len(msg))
		out = append(out, record(msg[:k])...)
		msg = msg[k:]
	}
	return out
}

func TestReadHello(t *testing.T) {
	real := goHello(t, "Registry.NPMjs.org.")
	cases := []struct {
		name   string
		in     []byte
		want   hello
		bad    bool
		target string // a host it must go to, or must not with ok false
		ok     bool
	}{
		{name: "go's own", in: real, want: hello{name: "registry.npmjs.org"}, target: "registry.npmjs.org", ok: true},
		{name: "go's own, to another", in: real, want: hello{name: "registry.npmjs.org"}, target: "pypi.org"},
		{name: "go's own, to an address", in: real, want: hello{name: "registry.npmjs.org"}, target: "5.6.7.8"},
		{name: "go's own, no name", in: goHello(t, ""), want: hello{}, target: "registry.npmjs.org"},
		{name: "no name, to an address", in: goHello(t, ""), want: hello{}, target: "5.6.7.8", ok: true},
		{name: "one byte a record", in: split(real, 1), want: hello{name: "registry.npmjs.org"}, target: "registry.npmjs.org", ok: true},
		{name: "built", in: built(ext{0, sni("pypi.org")}), want: hello{name: "pypi.org"}, target: "pypi.org", ok: true},
		{name: "no extensions", in: built(), want: hello{}, target: "pypi.org"},
		{name: "encrypted hello", in: built(ext{0, sni("pypi.org")}, ext{extECH, []byte{0}}), want: hello{name: "pypi.org", hidden: true}, target: "pypi.org"},
		{name: "encrypted name", in: built(ext{extESNI, []byte{0}}, ext{0, sni("pypi.org")}), want: hello{name: "pypi.org", hidden: true}, target: "pypi.org"},
		{name: "two names", in: built(ext{0, sni("pypi.org", "evil.example")}), bad: true},
		{name: "two name extensions", in: built(ext{0, sni("pypi.org")}, ext{0, sni("evil.example")}), bad: true},
		{name: "a name that isn't a host", in: built(ext{0, sni("pypi.org/x")}), bad: true},
		{name: "an empty name", in: built(ext{0, sni("")}), bad: true},
		{name: "plain http", in: []byte("GET / HTTP/1.1\r\nHost: pypi.org\r\n\r\n"), bad: true},
		{name: "an alert", in: []byte{21, 3, 3, 0, 2, 2, 40}, bad: true},
		{name: "a server hello", in: record([]byte{2, 0, 0, 0}), bad: true},
		{name: "past its record", in: record(append(built(ext{0, sni("pypi.org")})[5:], 1, 0, 0, 0)), bad: true},
		{name: "an empty record", in: append(record(nil), real...), bad: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := bytes.NewReader(append(append([]byte(nil), c.in...), "after the hello"...))
			raw, h, err := readHello(r)
			if c.bad {
				if !errors.Is(err, errNotHello) {
					t.Fatalf("read as %+v, %v", h, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if h != c.want {
				t.Errorf("hello %+v, want %+v", h, c.want)
			}
			// Everything read goes to the far end, and nothing past the hello is read.
			if !bytes.Equal(raw, c.in) {
				t.Errorf("read %d bytes of %d", len(raw), len(c.in))
			}
			if rest, _ := io.ReadAll(r); string(rest) != "after the hello" {
				t.Errorf("read past the hello: %q left", rest)
			}
			if got := h.goesTo(c.target); got != c.ok {
				t.Errorf("goes to %s: %v, want %v", c.target, got, c.ok)
			}
		})
	}
}

// A hello that stops partway is an error, not a hello with no name.
func TestReadHelloCutShort(t *testing.T) {
	real := goHello(t, "pypi.org")
	for _, n := range []int{0, 3, 5, 20, len(real) - 1} {
		if _, _, err := readHello(bytes.NewReader(real[:n])); err == nil {
			t.Errorf("%d bytes of %d read as a hello", n, len(real))
		}
	}
	// One that claims to go on past any bound is refused before it is read.
	huge := []byte{recordHandshake, 3, 1, 0, 4, handshakeHello, 0xff, 0xff, 0xff}
	if _, _, err := readHello(bytes.NewReader(huge)); !errors.Is(err, errNotHello) {
		t.Errorf("a 16 MiB hello: %v", err)
	}
}
