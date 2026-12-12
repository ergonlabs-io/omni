package quillmere

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/benchbrowser"
)

// roundTrip sends one raw request on a new connection, with pre in front of it.
func roundTrip(t *testing.T, addr, pre, req string) (int, string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, pre+req); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestAKeyedSiteAnswersOnlyTheBrowsersConnections(t *testing.T) {
	s, err := New("board", "")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = s.Serve(ctx, ln, "run-key") }()
	addr := ln.Addr().String()
	ua := "User-Agent: Mozilla/5.0 HeadlessChrome/158.0\r\n"
	get := "GET /board HTTP/1.1\r\nHost: " + addr + "\r\n" + ua + "Connection: close\r\n\r\n"
	form := "priority=P1&comment=x"
	post := "POST /board/ticket/PB-107/save HTTP/1.1\r\nHost: " + addr + "\r\n" + ua +
		"Content-Type: application/x-www-form-urlencoded\r\nContent-Length: " + itoa(len(form)) + "\r\nConnection: close\r\n\r\n" + form

	if code, body := roundTrip(t, addr, benchbrowser.Preamble("run-key"), get); code != http.StatusOK || !strings.Contains(body, "PB-107") {
		t.Fatalf("the browser's connection: %d %.200s", code, body)
	}
	for name, pre := range map[string]string{"none": "", "wrong key": benchbrowser.Preamble("guess"), "prefix only": benchbrowser.PreamblePrefix + "\r\n"} {
		if code, body := roundTrip(t, addr, pre, get); code != http.StatusForbidden || strings.Contains(body, "PB-107") {
			t.Errorf("%s: GET answered: %d %.200s", name, code, body)
		}
		if code, _ := roundTrip(t, addr, pre, post); code != http.StatusForbidden {
			t.Errorf("%s: POST answered: %d", name, code)
		}
	}
	st := s.Snapshot()
	if len(st.Events) != 0 || st.Values["ticket/PB-107/priority"] == "P1" {
		t.Fatalf("a refused request changed the site: %+v", st.Events)
	}
	if st.Refused != 6 || st.Requests != 7 || !strings.HasPrefix(st.Paths[len(st.Paths)-1], "REFUSED POST ") {
		t.Fatalf("refusals not recorded: refused %d of %d, %v", st.Refused, st.Requests, st.Paths)
	}
}
