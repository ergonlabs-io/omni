package relay

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// hostileRelay is a relay on loopback that signs a device in as the real one does
// and then does what script says: the relay is untrusted, so the client has to
// survive anything it sends. It returns the origin to dial.
func hostileRelay(t testing.TB, script func(ws *websocket.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ws := websocket.Server{
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler: func(ws *websocket.Conn) {
			defer ws.Close()
			ws.PayloadType = websocket.BinaryFrame
			_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
			if err := websocket.Message.Send(ws, frame(msgChallenge, make([]byte, challengeLen))); err != nil {
				return
			}
			var msg []byte
			if err := websocket.Message.Receive(ws, &msg); err != nil || len(msg) != authLen {
				return
			}
			dev := DeviceID(msg[1 : 1+32])
			if err := websocket.Message.Send(ws, frame(msgAuthOK, dev[:])); err != nil {
				return
			}
			script(ws)
		},
	}
	srv := &http.Server{Handler: ws, ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "ws://" + ln.Addr().String()
}

// A refusal with no code in it is still a refusal: a relay that sends one hasn't
// taken the envelope, so Send must not say it has, or the daemon tries no other
// relay and the message is lost.
func TestARefusalWithNoCodeIsNotAnAccept(t *testing.T) {
	origin := hostileRelay(t, func(ws *websocket.Conn) {
		var msg []byte
		if err := websocket.Message.Receive(ws, &msg); err != nil || len(msg) < 1+FixedHeaderLen || msg[0] != msgSend {
			return
		}
		h, err := ParseHeader(msg[1:])
		if err != nil {
			return
		}
		_ = websocket.Message.Send(ws, frame(msgRejected, h.RelayID[:]))
		time.Sleep(time.Second) // sleep: the hostile relay lingers after rejecting
	})
	d := newDevice(t)
	c, err := Dial(context.Background(), origin, d, DialOptions{AllowInsecure: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	env, _ := seal(t, d, []byte("x"), time.Now().Add(time.Hour))
	err = c.Send(ctx5(t), env)
	if err == nil {
		t.Fatal("a refusal with no code was taken as the relay storing the envelope")
	}
	// Not one the daemon takes as the envelope's fault, which would stop it trying
	// another relay.
	if rejectCode(err) != CodeUnavailable {
		t.Fatalf("refused with %v", err)
	}
}
