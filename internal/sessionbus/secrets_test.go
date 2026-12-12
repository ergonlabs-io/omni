package sessionbus

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBusAddresses(t *testing.T) {
	for _, c := range []struct {
		name string
		env  map[string]string
		want []address
	}{
		{"nothing set", nil, []address{{"unix", "/run/user/1000/bus"}}},
		{"runtime directory", map[string]string{"XDG_RUNTIME_DIR": "/var/run/me"}, []address{{"unix", "/var/run/me/bus"}}},
		{"a path, escaped", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/tmp/my%20bus,guid=ab"}, []address{{"unix", "/tmp/my bus"}}},
		{"abstract", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:abstract=/tmp/dbus-x,guid=1"}, []address{{"unix", "@/tmp/dbus-x"}}},
		{"runtime=yes", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:runtime=yes", "XDG_RUNTIME_DIR": "/r"}, []address{{"unix", "/r/bus"}}},
		{"tcp only", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "tcp:host=localhost,port=1"}, nil},
		{"several", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "tcp:host=x,port=1;unix:path=/a;unix:path=/b"}, []address{{"unix", "/a"}, {"unix", "/b"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := busAddresses(func(k string) string { return c.env[k] }, 1000)
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

// socketDir is a folder short enough for a Unix socket's path on macOS.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "omnisb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// fakeBus is a session bus that takes one client, checks it authenticates as uid and
// says hello first, and answers the Secret Service's OpenSession with ok, or with the
// error the bus gives when nothing owns the name.
func fakeBus(t *testing.T, uid int, secrets bool) (env func(string) string, calls <-chan []string) {
	t.Helper()
	sock := filepath.Join(socketDir(t), "bus")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan []string, 1)
	go func() {
		var seen []string
		defer func() { got <- seen }()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		line, _ := r.ReadString('\n')
		if line != "\x00AUTH EXTERNAL "+hex.EncodeToString([]byte(strconv.Itoa(uid)))+"\r\n" {
			seen = append(seen, "bad auth "+strconv.Quote(line))
			io.WriteString(conn, "REJECTED EXTERNAL\r\n")
			return
		}
		io.WriteString(conn, "OK 0123456789abcdef0123456789abcdef\r\n")
		if line, _ := r.ReadString('\n'); line != "BEGIN\r\n" {
			seen = append(seen, "no BEGIN")
			return
		}
		for {
			serial, member, sig, body, err := readCall(r)
			if err != nil {
				return
			}
			seen = append(seen, member+"("+sig+")")
			switch member {
			case "Hello":
				// A signal first, as a real bus sends NameAcquired, which the client passes over.
				conn.Write(reply(msgCall+3, 0, "", nil))
				conn.Write(reply(msgReturn, serial, "", stringBody(":1.7")))
			case "OpenSession":
				if !bytes.Equal(body, openSessionBody) {
					seen = append(seen, "body "+hex.EncodeToString(body))
				}
				if secrets {
					conn.Write(reply(msgReturn, serial, "", nil))
				} else {
					conn.Write(reply(msgError, serial, "org.freedesktop.DBus.Error.ServiceUnknown", nil))
				}
			}
		}
	}()
	return func(k string) string {
		if k == "DBUS_SESSION_BUS_ADDRESS" {
			return "tcp:host=127.0.0.1,port=9;unix:path=" + sock + ",guid=0123"
		}
		return ""
	}, got
}

// openSessionBody is OpenSession's "sv" arguments, "plain" and <"">, as the
// specification lays them out: a string, a signature, then a string aligned to 4.
var openSessionBody = []byte{
	5, 0, 0, 0, 'p', 'l', 'a', 'i', 'n', 0,
	1, 's', 0,
	0, 0, 0,
	0, 0, 0, 0, 0,
}

func stringBody(s string) []byte {
	var e encoder
	e.str(s)
	return e.b
}

// reply is a message from the bus: a return or an error for serial, or a signal.
func reply(kind byte, serial uint32, errName string, body []byte) []byte {
	var e encoder
	e.b = append(e.b, 'l', kind, 0, 1)
	e.u32(uint32(len(body)))
	e.u32(99)
	e.u32(0)
	start := len(e.b)
	if serial != 0 {
		e.align(8)
		e.b = append(e.b, fieldReplySerial)
		e.sig("u")
		e.u32(serial)
	}
	if errName != "" {
		e.field(fieldErrorName, 's', errName)
	}
	e.field(7, 's', "org.freedesktop.DBus")
	if len(body) > 0 {
		e.field(fieldSignature, 'g', "s")
	}
	binary.LittleEndian.PutUint32(e.b[12:16], uint32(len(e.b)-start))
	e.align(8)
	return append(e.b, body...)
}

// readCall reads a method call the client sent, as a bus would.
func readCall(r *bufio.Reader) (serial uint32, member, signature string, body []byte, err error) {
	var fixed [16]byte
	if _, err = io.ReadFull(r, fixed[:]); err != nil {
		return
	}
	if fixed[0] != 'l' || fixed[1] != msgCall || fixed[3] != 1 {
		err = errors.New("not a little-endian method call")
		return
	}
	bodyLen := binary.LittleEndian.Uint32(fixed[4:8])
	serial = binary.LittleEndian.Uint32(fixed[8:12])
	fieldsLen := binary.LittleEndian.Uint32(fixed[12:16])
	rest := make([]byte, int((fieldsLen+7)&^7)+int(bodyLen))
	if _, err = io.ReadFull(r, rest); err != nil {
		return
	}
	fields := rest[:fieldsLen]
	for i := 0; i < len(fields); {
		for (i+16)%8 != 0 {
			i++
		}
		code, n := fields[i], int(fields[i+1])
		typ := string(fields[i+2 : i+2+n])
		i += 3 + n
		var v string
		if typ == "g" {
			l := int(fields[i])
			v = string(fields[i+1 : i+1+l])
			i += 2 + l
		} else {
			for (i+16)%4 != 0 {
				i++
			}
			l := int(binary.LittleEndian.Uint32(fields[i:]))
			v = string(fields[i+4 : i+4+l])
			i += 5 + l
		}
		switch code {
		case fieldMember:
			member = v
		case fieldSignature:
			signature = v
		}
	}
	body = rest[(fieldsLen+7)&^7:]
	return
}

func TestASecretServiceThatOpensASessionIsAKeyring(t *testing.T) {
	env, calls := fakeBus(t, 1234, true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := SecretService(ctx, env, 1234); err != nil {
		t.Fatal(err)
	}
	if got := <-calls; !slices.Equal(got, []string{"Hello()", "OpenSession(sv)"}) {
		t.Fatalf("the bus saw %q", got)
	}
}

func TestABusWithNoSecretServiceIsNoKeyring(t *testing.T) {
	env, calls := fakeBus(t, 1234, false)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := SecretService(ctx, env, 1234); !errors.Is(err, ErrNoSecretService) {
		t.Fatalf("got %v", err)
	}
	if got := <-calls; !slices.Equal(got, []string{"Hello()", "OpenSession(sv)"}) {
		t.Fatalf("the bus saw %q", got)
	}
}

func TestNoBusIsNoKeyring(t *testing.T) {
	dir := socketDir(t)
	env := func(k string) string {
		if k == "XDG_RUNTIME_DIR" {
			return dir
		}
		return ""
	}
	if err := SecretService(context.Background(), env, 1234); err == nil || errors.Is(err, ErrNoSecretService) {
		t.Fatalf("got %v", err)
	}
	tcpOnly := func(k string) string {
		if k == "DBUS_SESSION_BUS_ADDRESS" {
			return "tcp:host=127.0.0.1,port=9"
		}
		return ""
	}
	if err := SecretService(context.Background(), tcpOnly, 1234); err == nil || !strings.Contains(err.Error(), "no session bus") {
		t.Fatalf("got %v", err)
	}
}

func TestABusThatHangsIsNoKeyring(t *testing.T) {
	sock := filepath.Join(socketDir(t), "bus")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			defer c.Close()
			// sleep: a server that never answers, so the caller's deadline is what ends it
			time.Sleep(5 * time.Second)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = SecretService(ctx, func(k string) string {
		if k == "DBUS_SESSION_BUS_ADDRESS" {
			return "unix:path=" + sock
		}
		return ""
	}, 1234)
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("got %v after %v", err, time.Since(start))
	}
}

// A real dbus-daemon, where one is installed, with nothing that keeps secrets on it.
// It parses what omni sends, so a message it couldn't read would end the connection
// rather than come back as an unknown service.
func TestARealBusWithNoSecretServiceIsNoKeyring(t *testing.T) {
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon installed")
	}
	dir := socketDir(t)
	sock := filepath.Join(dir, "bus")
	config := filepath.Join(dir, "bus.conf")
	if err := os.WriteFile(config, []byte(`<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:path=`+sock+`</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(daemon, "--config-file="+config, "--nofork", "--nopidfile", "--nosyslog")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	// The socket's file is there once it is bound, which is before anything can
	// connect to it, so what is waited for is a connection.
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := net.Dial("unix", sock)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("dbus-daemon didn't listen: %v", err)
		}
		// sleep: polls until dbus-daemon listens; it has no ready signal
		time.Sleep(20 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	env := func(k string) string {
		if k == "DBUS_SESSION_BUS_ADDRESS" {
			return "unix:path=" + sock
		}
		return ""
	}
	if err := SecretService(ctx, env, os.Getuid()); !errors.Is(err, ErrNoSecretService) {
		t.Fatalf("got %v", err)
	}
}
