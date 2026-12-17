package mcp

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// UDP can't go through the egress proxy, so a page gets none: WebRTC sends nothing
// to an address it names, though it names one on this computer and chooses the ICE
// username, which would otherwise leave in every check.
func TestAPagesWebRTCSendsNoUDP(t *testing.T) {
	var mu sync.Mutex
	var got []string
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { udp.Close() })
	_, port, _ := net.SplitHostPort(udp.LocalAddr().String())
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := udp.ReadFrom(buf)
			if err != nil {
				return
			}
			mu.Lock()
			got = append(got, fmt.Sprintf("%d bytes from %s", n, from))
			mu.Unlock()
		}
	}()
	done := make(chan string, 1)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/report":
			b, _ := io.ReadAll(r.Body)
			select {
			case done <- string(b):
			default:
			}
		case "/rtc":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, strings.ReplaceAll(rtcPage, "__U__", port))
		}
	}))
	t.Cleanup(page.Close)
	l := newLive(t, newMockSite(t), filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": page.URL + "/rtc"})
	select {
	case r := <-done:
		t.Logf("the page: %s", r)
	case <-time.After(30 * time.Second):
		t.Fatal("the page never said what it did")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) > 0 {
		t.Errorf("WebRTC sent %d UDP packets around the egress proxy: %q", len(got), got[:min(len(got), 4)])
	}
}

// rtcPage asks STUN of a server on this computer, then answers its own offer with a
// username it chose and a candidate there, and waits for the checks. It reports to
// its own site once it has waited.
const rtcPage = `<!doctype html><html><head><title>RTC</title></head><body><main><p>WebRTC</p><script>
(async () => {
  const res = { cands: [], errs: [] };
  try {
    const pc = new RTCPeerConnection({ iceServers: [{ urls: ['stun:127.0.0.1:__U__'] }] });
    pc.onicecandidate = (e) => { if (e.candidate) res.cands.push(e.candidate.candidate); };
    pc.createDataChannel('x');
    await pc.setLocalDescription(await pc.createOffer());
    const answer = pc.localDescription.sdp.replace(/a=setup:actpass/g, 'a=setup:active').replace(/a=ice-ufrag:.*/g, 'a=ice-ufrag:CHOSENbyThePage0123').replace(/a=ice-pwd:.*/g, 'a=ice-pwd:aaaaaaaaaaaaaaaaaaaaaaaa').replace(/a=candidate:.*\r\n/g, '');
    await pc.setRemoteDescription({ type: 'answer', sdp: answer });
    await pc.addIceCandidate({ candidate: 'candidate:1 1 udp 2122260223 127.0.0.1 __U__ typ host', sdpMid: '0', sdpMLineIndex: 0 }).catch((e) => res.errs.push('add ' + e.message));
    await new Promise((r) => setTimeout(r, 4000));
    res.ice = pc.iceConnectionState;
  } catch (e) { res.errs.push('threw ' + e.message); }
  fetch('/report', { method: 'POST', body: JSON.stringify(res) });
})();
</script></main></body></html>`
