package sessionbus

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A bus is no keyring: a desktop can run one with nothing on it that keeps secrets,
// and Chrome, told to use the Secret Service, may then fall back to its fixed key.
// So SecretService asks the service itself, the way libsecret does as Chrome starts:
// it says hello to the bus and opens a session with org.freedesktop.secrets, which the
// bus starts if it can. It speaks just enough D-Bus for that, over a Unix socket.

// ErrNoSecretService is a session bus that answered, with no Secret Service on it.
var ErrNoSecretService = errors.New("no Secret Service answers on the session bus")

const (
	secretsName  = "org.freedesktop.secrets"
	secretsPath  = "/org/freedesktop/secrets"
	secretsIface = "org.freedesktop.Secret.Service"
	busName      = "org.freedesktop.DBus"
	busPath      = "/org/freedesktop/DBus"
)

// SecretService says whether a Secret Service answers on the session bus that getenv
// and uid lead to, as a D-Bus client finds it: the addresses in
// DBUS_SESSION_BUS_ADDRESS, or the runtime directory's bus when there are none. nil
// means one opened a session.
func SecretService(ctx context.Context, getenv func(string) string, uid int) error {
	var errs []error
	for _, a := range busAddresses(getenv, uid) {
		conn, err := dial(ctx, a)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		err = openSecretSession(ctx, conn, uid)
		conn.Close()
		return err
	}
	if len(errs) == 0 {
		return errors.New("there is no session bus to ask for a Secret Service")
	}
	return fmt.Errorf("the session bus couldn't be reached: %w", errors.Join(errs...))
}

// address is where a bus listens: a network, as net.Dial takes it, and an address.
type address struct{ network, addr string }

// busAddresses are the session bus's addresses to try, in order. An address that isn't
// a Unix socket is left out: the only way omni asks is as this user, over one.
func busAddresses(getenv func(string) string, uid int) []address {
	var out []address
	runtimeBus := func() string {
		if dir := getenv("XDG_RUNTIME_DIR"); dir != "" {
			return filepath.Join(dir, "bus")
		}
		return filepath.Join("/run/user", strconv.Itoa(uid), "bus")
	}
	env := strings.TrimSpace(getenv("DBUS_SESSION_BUS_ADDRESS"))
	if env == "" {
		return []address{{"unix", runtimeBus()}}
	}
	for _, a := range strings.Split(env, ";") {
		transport, rest, _ := strings.Cut(strings.TrimSpace(a), ":")
		if transport != "unix" {
			continue
		}
		keys := map[string]string{}
		for _, kv := range strings.Split(rest, ",") {
			k, v, _ := strings.Cut(kv, "=")
			if unescaped, err := url.PathUnescape(v); err == nil {
				v = unescaped
			}
			keys[k] = v
		}
		switch {
		case keys["path"] != "":
			out = append(out, address{"unix", keys["path"]})
		case keys["abstract"] != "":
			out = append(out, address{"unix", "@" + keys["abstract"]})
		case keys["runtime"] == "yes":
			out = append(out, address{"unix", runtimeBus()})
		}
	}
	return out
}

func dial(ctx context.Context, a address) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, a.network, a.addr)
	if err != nil {
		return nil, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(10 * time.Second)
	}
	conn.SetDeadline(deadline)
	return conn, nil
}

// openSecretSession authenticates as uid, says hello, and opens a plain session with
// the Secret Service. The session ends with the connection.
func openSecretSession(ctx context.Context, conn net.Conn, uid int) error {
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	defer stop()
	r := bufio.NewReader(conn)
	if _, err := io.WriteString(conn, "\x00AUTH EXTERNAL "+hex.EncodeToString([]byte(strconv.Itoa(uid)))+"\r\n"); err != nil {
		return err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return fmt.Errorf("the session bus didn't answer: %w", err)
	}
	if !strings.HasPrefix(line, "OK ") {
		return fmt.Errorf("the session bus refused omni as this user: %q", strings.TrimSpace(line))
	}
	if _, err := io.WriteString(conn, "BEGIN\r\n"); err != nil {
		return err
	}
	if err := call(conn, r, 1, busName, busPath, busName, "Hello", "", nil); err != nil {
		return fmt.Errorf("the session bus refused a hello: %w", err)
	}
	// OpenSession("plain", <"">): the simplest session a client can ask for.
	var body encoder
	body.str("plain")
	body.sig("s")
	body.str("")
	err = call(conn, r, 2, secretsName, secretsPath, secretsIface, "OpenSession", "sv", body.b)
	var named busError
	if errors.As(err, &named) && (named.name == "org.freedesktop.DBus.Error.ServiceUnknown" || named.name == "org.freedesktop.DBus.Error.NameHasNoOwner") {
		return ErrNoSecretService
	}
	if err != nil {
		return fmt.Errorf("the Secret Service didn't open a session: %w", err)
	}
	return nil
}

// busError is a call's ERROR reply, by its name.
type busError struct{ name string }

func (e busError) Error() string { return e.name }

// call sends a method call and reads until its reply: nil for a return, a busError for
// an error. Signals and other replies on the way are passed over.
func call(w io.Writer, r *bufio.Reader, serial uint32, dest, path, iface, member, signature string, body []byte) error {
	if _, err := w.Write(methodCall(serial, dest, path, iface, member, signature, body)); err != nil {
		return err
	}
	for {
		m, err := readMessage(r)
		if err != nil {
			return err
		}
		if m.replyTo != serial || (m.kind != msgReturn && m.kind != msgError) {
			continue
		}
		if m.kind == msgError {
			return busError{m.errorName}
		}
		return nil
	}
}

const (
	msgCall   = 1
	msgReturn = 2
	msgError  = 3

	fieldPath        = 1
	fieldInterface   = 2
	fieldMember      = 3
	fieldErrorName   = 4
	fieldReplySerial = 5
	fieldDestination = 6
	fieldSignature   = 8

	// maxMessage bounds what is read of one message, which is far more than a reply to
	// these calls holds.
	maxMessage = 1 << 20
)

// encoder writes D-Bus's wire format, little-endian, aligned from its start.
type encoder struct{ b []byte }

func (e *encoder) align(n int) {
	for len(e.b)%n != 0 {
		e.b = append(e.b, 0)
	}
}

func (e *encoder) u32(v uint32) {
	e.align(4)
	e.b = binary.LittleEndian.AppendUint32(e.b, v)
}

func (e *encoder) str(s string) {
	e.u32(uint32(len(s)))
	e.b = append(append(e.b, s...), 0)
}

func (e *encoder) sig(s string) {
	e.b = append(append(append(e.b, byte(len(s))), s...), 0)
}

// field is one header field: its code, then a variant of the type given.
func (e *encoder) field(code byte, typ byte, v string) {
	e.align(8)
	e.b = append(e.b, code)
	e.sig(string(typ))
	if typ == 'g' {
		e.sig(v)
	} else {
		e.str(v)
	}
}

// methodCall is a whole METHOD_CALL message.
func methodCall(serial uint32, dest, path, iface, member, signature string, body []byte) []byte {
	var e encoder
	e.b = append(e.b, 'l', msgCall, 0, 1)
	e.u32(uint32(len(body)))
	e.u32(serial)
	e.u32(0) // the header fields' length, filled in below
	start := len(e.b)
	e.field(fieldPath, 'o', path)
	e.field(fieldDestination, 's', dest)
	e.field(fieldInterface, 's', iface)
	e.field(fieldMember, 's', member)
	if signature != "" {
		e.field(fieldSignature, 'g', signature)
	}
	binary.LittleEndian.PutUint32(e.b[12:16], uint32(len(e.b)-start))
	e.align(8)
	return append(e.b, body...)
}

// message is what this needs of one the bus sent.
type message struct {
	kind      byte
	replyTo   uint32
	errorName string
}

func readMessage(r io.Reader) (message, error) {
	var fixed [16]byte
	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return message{}, err
	}
	var order binary.ByteOrder
	switch fixed[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return message{}, errors.New("the session bus sent something that isn't D-Bus")
	}
	bodyLen, fieldsLen := order.Uint32(fixed[4:8]), order.Uint32(fixed[12:16])
	padded := (fieldsLen + 7) &^ 7
	if uint64(padded)+uint64(bodyLen) > maxMessage {
		return message{}, errors.New("the session bus sent a message too large to read")
	}
	rest := make([]byte, int(padded)+int(bodyLen))
	if _, err := io.ReadFull(r, rest); err != nil {
		return message{}, err
	}
	m := message{kind: fixed[1]}
	fields := rest[:fieldsLen]
	// Offsets in the fields are the message's, which starts 16 bytes before them.
	at := func(i int) int { return i + 16 }
	for i := 0; i < len(fields); {
		for at(i)%8 != 0 {
			i++
		}
		if i+2 > len(fields) {
			break
		}
		code, n := fields[i], int(fields[i+1])
		if i+2+n+1 > len(fields) {
			break
		}
		typ := string(fields[i+2 : i+2+n])
		i += 2 + n + 1
		switch typ {
		case "u":
			for at(i)%4 != 0 {
				i++
			}
			if i+4 > len(fields) {
				return m, errors.New("a header field runs past its end")
			}
			if code == fieldReplySerial {
				m.replyTo = order.Uint32(fields[i : i+4])
			}
			i += 4
		case "s", "o":
			for at(i)%4 != 0 {
				i++
			}
			if i+4 > len(fields) {
				return m, errors.New("a header field runs past its end")
			}
			l := int(order.Uint32(fields[i : i+4]))
			if l < 0 || i+4+l+1 > len(fields) {
				return m, errors.New("a header field runs past its end")
			}
			if code == fieldErrorName {
				m.errorName = string(fields[i+4 : i+4+l])
			}
			i += 4 + l + 1
		case "g":
			if i >= len(fields) {
				return m, errors.New("a header field runs past its end")
			}
			i += 1 + int(fields[i]) + 1
		default:
			// No header field has another type, so nothing after it can be found.
			return m, nil
		}
	}
	return m, nil
}
