package daemon

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/schedule"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A watch's check, under the real sandbox with no run going: it gets what the session's
// commands get and nothing more, and what it prints is bounded.
func TestACheckRunsUnderTheRealSandbox(t *testing.T) {
	workspace, outside := folder(t), folder(t)
	secret := filepath.Join(outside, "secret")
	writePolicyFile(t, secret, "outside\n")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	connect := fmt.Sprintf(`if exec 3<>/dev/tcp/127.0.0.1/%d; then echo reached; else echo refused; fi`, port)

	folders := []event.Folder{rw(workspace)}
	meta := event.SessionMeta{ID: "ses_watch", Kind: api.NativeKind, Folders: folders}
	check := func(n *Native, command string) tools.CheckResult {
		t.Helper()
		got, err := n.Check(context.Background(), api.NativeSession{Meta: meta, Log: noLog{}}, command)
		if err != nil {
			t.Fatalf("%s: %v", command, err)
		}
		return got
	}

	// Without a sandbox it does reach them, so what follows isn't saying nothing.
	free := &Native{Confine: func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil }}
	if got := check(free, connect); !strings.Contains(got.Output, "reached") {
		t.Fatalf("%+v", got)
	}

	n := &Native{Confine: func(api.NativeSession) (Confinement, error) { return fakeHomeBox(t, folders), nil }}
	if got := check(n, "touch inside; pwd"); got.ExitCode != 0 || !strings.Contains(got.Output, filepath.Base(workspace)) {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(filepath.Join(workspace, "inside")); err != nil {
		t.Fatal(err)
	}
	if got := check(n, "touch "+filepath.Join(outside, "written")+" 2>/dev/null"); got.ExitCode == 0 {
		t.Fatalf("it wrote outside the session's folders: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(outside, "written")); err == nil {
		t.Fatal("it wrote outside the session's folders")
	}
	if got := check(n, "cat "+secret+" 2>/dev/null"); got.ExitCode == 0 || strings.Contains(got.Output, "outside") {
		t.Fatalf("it read outside the session's folders: %+v", got)
	}
	if got := check(n, connect+" 2>/dev/null"); strings.Contains(got.Output, "reached") {
		t.Fatalf("it reached the network: %+v", got)
	}
	got := check(n, "head -c 100000 /dev/zero | tr '\\0' x")
	if int64(len(got.Output)) > schedule.MaxCheckOutput+200 || got.OutputBytes != 100000 {
		t.Fatalf("%d bytes kept of %d", len(got.Output), got.OutputBytes)
	}
}
