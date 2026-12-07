package egress

import (
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
)

// A tunnel's first flight, read so the proxy can hold it to the host it was decided
// for. CONNECT names a host and the proxy checks that one, but what the tunnel
// carries names its own: a TLS hello's server name picks the site at the far end,
// and a CDN serves many sites from one address. So a tunnel that ServerName holds
// must open with a TLS ClientHello (RFC 8446, 4.1.2), whose server_name (RFC 6066,
// 3) is the host the tunnel was opened for, spelled once, and nothing hides it.
//
// What this can't see: the HTTP inside TLS. A site that serves another's Host header
// over a connection named for itself (domain fronting) still can. Most large CDNs
// now refuse that, and the proxy doesn't look inside TLS.

const (
	recordHandshake   = 22
	handshakeHello    = 1
	maxRecord         = 1 << 14 // a plaintext record's most, RFC 8446 5.1
	maxHello          = 1 << 15 // a hello this long is already far past any client's
	extServerName     = 0
	extECH            = 0xfe0d // encrypted_client_hello
	extESNI           = 0xffce // its draft predecessor, encrypted_server_name
	serverNameHost    = 0
	alertAccessDenied = 49
)

// hello is what a ClientHello says about where it is going.
type hello struct {
	// name is the server name, as the proxy compares hosts, or "" when there is none.
	name string
	// hidden is set when the hello carries an encrypted hello, whose real name the
	// proxy can't read. The name it shows then is only the front.
	hidden bool
}

var errNotHello = errors.New("not a TLS ClientHello")

// readHello reads one ClientHello from r, record by record, and reads nothing past
// the record it ends in. It returns every byte it read, for the far end, and what
// the hello says. Anything it can't read as exactly one well-formed hello is an
// error, so what it doesn't understand is refused rather than let through.
func readHello(r io.Reader) ([]byte, hello, error) {
	var raw, msg []byte
	for {
		var hdr [5]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return raw, hello{}, err
		}
		raw = append(raw, hdr[:]...)
		n := int(binary.BigEndian.Uint16(hdr[3:]))
		// A hello may come in many records, each with its own header, so what is
		// read for one is bounded at twice the hello's own bound.
		if hdr[0] != recordHandshake || hdr[1] != 3 || n == 0 || n > maxRecord || len(raw)+n > 2*maxHello {
			return raw, hello{}, errNotHello
		}
		start := len(raw)
		raw = append(raw, make([]byte, n)...)
		if _, err := io.ReadFull(r, raw[start:]); err != nil {
			return raw, hello{}, err
		}
		msg = append(msg, raw[start:]...)
		if len(msg) < 4 {
			continue
		}
		if msg[0] != handshakeHello {
			return raw, hello{}, errNotHello
		}
		size := int(msg[1])<<16 | int(msg[2])<<8 | int(msg[3])
		if size > maxHello {
			return raw, hello{}, errNotHello
		}
		if len(msg) < 4+size {
			continue
		}
		// The hello has to end where its record does: a record that goes on into
		// the next message is one this reader would have to split.
		if len(msg) != 4+size {
			return raw, hello{}, errNotHello
		}
		h, err := parseHello(msg[4:])
		return raw, h, err
	}
}

// parseHello reads a ClientHello's body.
func parseHello(b []byte) (hello, error) {
	s := cursor(b)
	var h hello
	if !s.skip(2+32) || !s.skipVec(1) || !s.skipVec(2) || !s.skipVec(1) {
		return h, errNotHello
	}
	if len(s) == 0 {
		return h, nil // no extensions at all, so no name
	}
	exts, ok := s.vec(2)
	if !ok || len(s) != 0 {
		return h, errNotHello
	}
	seen := map[uint16]bool{}
	for len(exts) > 0 {
		typ, ok1 := exts.u16()
		data, ok2 := exts.vec(2)
		if !ok1 || !ok2 {
			return h, errNotHello
		}
		// One of each: a proxy and a server reading different copies of the
		// same extension would go to different hosts.
		if seen[typ] {
			return h, errNotHello
		}
		seen[typ] = true
		switch typ {
		case extServerName:
			name, err := parseServerName(data)
			if err != nil {
				return h, err
			}
			h.name = name
		case extECH, extESNI:
			h.hidden = true
		}
	}
	return h, nil
}

// parseServerName reads server_name's list, which may name one host and nothing
// else.
func parseServerName(b []byte) (string, error) {
	s := cursor(b)
	list, ok := s.vec(2)
	if !ok || len(s) != 0 || len(list) == 0 {
		return "", errNotHello
	}
	typ, ok1 := list.u8()
	name, ok2 := list.vec(2)
	if !ok1 || !ok2 || typ != serverNameHost || len(name) == 0 || len(list) != 0 {
		return "", errNotHello
	}
	host := normalHost(string(name))
	if !validHost(host) {
		return "", errNotHello
	}
	return host, nil
}

// cursor reads a TLS message front to back.
type cursor []byte

func (c *cursor) skip(n int) bool {
	if len(*c) < n {
		return false
	}
	*c = (*c)[n:]
	return true
}

func (c *cursor) u8() (byte, bool) {
	if len(*c) < 1 {
		return 0, false
	}
	v := (*c)[0]
	*c = (*c)[1:]
	return v, true
}

func (c *cursor) u16() (uint16, bool) {
	if len(*c) < 2 {
		return 0, false
	}
	v := binary.BigEndian.Uint16(*c)
	*c = (*c)[2:]
	return v, true
}

// vec reads a vector whose length is the next lenBytes bytes, 1 or 2.
func (c *cursor) vec(lenBytes int) (cursor, bool) {
	if len(*c) < lenBytes {
		return nil, false
	}
	n := int((*c)[0])
	if lenBytes == 2 {
		n = int(binary.BigEndian.Uint16(*c))
	}
	*c = (*c)[lenBytes:]
	if len(*c) < n {
		return nil, false
	}
	v := (*c)[:n]
	*c = (*c)[n:]
	return v, true
}

func (c *cursor) skipVec(lenBytes int) bool {
	_, ok := c.vec(lenBytes)
	return ok
}

// goesTo decides a hello for a tunnel opened for host. A tunnel for a name has
// to name it; one for an address, which a hello can't name, has to name nothing,
// since a name there would be a host nobody decided.
func (h hello) goesTo(host string) bool {
	if h.hidden {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return h.name == ""
	}
	return h.name == host
}

// accessDenied is the TLS alert a refused hello gets when the proxy may say why, so
// the command's TLS library reports a refusal rather than a dropped connection.
var accessDenied = []byte{21, 3, 3, 0, 2, 2, alertAccessDenied}
