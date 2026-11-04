package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// Safe launch exists (C2-08), so the gate is open: what keeps the bridge off is that
// a person has to ask, and that a launch is refused unless it is safe.
func TestTheGateIsOpenForSafeLaunch(t *testing.T) {
	if err := Gate(); err != nil {
		t.Fatalf("the bridge is shut: %v", err)
	}
}

// The gate is a variable so a test binary can open it, which makes every file that
// ships a way to open it for real. So none may: not by assigning it, and not by taking
// its address, in any package.
func TestNothingOpensTheGate(t *testing.T) {
	root := filepath.Join("..", "..")
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".claude" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		scanned++
		isGate := func(e ast.Expr) bool {
			switch x := e.(type) {
			case *ast.Ident:
				return x.Name == "Gate"
			case *ast.SelectorExpr:
				return x.Sel.Name == "Gate"
			}
			return false
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					if isGate(lhs) {
						t.Errorf("%s assigns the gate", fset.Position(x.Pos()))
					}
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND && isGate(x.X) {
					t.Errorf("%s takes the gate's address", fset.Position(x.Pos()))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 100 {
		t.Fatalf("scanned only %d files: this isn't looking at the repo", scanned)
	}
}

func TestATicketKeepsItsSecretToItself(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tickets")
	a, err := Issue(dir, "/run/bridge.sock", "ses_A")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Issue(dir, "/run/bridge.sock", "ses_A")
	if err != nil {
		t.Fatal(err)
	}
	if a.Path == b.Path || a.Server == b.Server || a.Key == b.Key {
		t.Fatalf("two launches share something: %+v %+v", a, b)
	}
	if !strings.HasPrefix(a.Server, serverPrefix) || strings.ContainsAny(a.Server, ".:/") {
		t.Fatalf("not a name every agent takes: %q", a.Server)
	}
	ticket, err := ReadTicket(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	if len(ticket.Secret) != 64 || ticket.Session != "ses_A" {
		t.Fatalf("%+v", ticket)
	}
	if strings.Contains(a.Path+a.Server+a.Key+a.Dir, ticket.Secret) {
		t.Fatalf("what goes on a command line has the secret in it: %+v", a)
	}
	if a.Key != firstparty.Key(ticket.Secret) {
		t.Fatal("the key doesn't check this secret")
	}
	file, err := os.Stat(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	folder, err := os.Stat(a.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if file.Mode().Perm() != 0o600 || folder.Mode().Perm() != 0o700 {
		t.Fatalf("%v %v", file.Mode(), folder.Mode())
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.Dir); !os.IsNotExist(err) {
		t.Fatal("the ticket outlived its launch")
	}
}

func TestReadTicketRefusesAnythingElse(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"junk":       "not json",
		"empty":      "{}",
		"no secret":  `{"session":"ses_A","socket":"/s"}`,
		"no session": `{"secret":"x","socket":"/s"}`,
	} {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadTicket(path); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	if _, err := ReadTicket(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing file read")
	}
}

// relayTo runs lines through Relay to a handler on a real socket.
func relayTo(t *testing.T, handler http.Handler, lines ...string) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go server.Serve(ln)
	t.Cleanup(func() { server.Close() })
	var out bytes.Buffer
	ticket := Ticket{Session: "ses_A", Secret: strings.Repeat("a", 64), Socket: socket}
	if err := Relay(context.Background(), ticket, strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "br")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestTheRelayCarriesWithoutDeciding(t *testing.T) {
	var sawAuth, sawHost, sawPath string
	got := relayTo(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth, sawHost, sawPath = r.Header.Get("Authorization"), r.Host, r.URL.Path
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}` + "\n"))
	}), `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	if got != `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n" {
		t.Fatalf("%q", got)
	}
	if sawAuth != "Bearer "+strings.Repeat("a", 64) || sawHost != firstparty.Host || sawPath != "/mcp/ses_A" {
		t.Fatalf("%q %q %q", sawAuth, sawHost, sawPath)
	}
}

func TestARefusedCallFailsAsThatCall(t *testing.T) {
	refuse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { firstparty.Refuse(w) })
	got := relayTo(t, refuse,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"a","method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`,
	)
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 2 {
		t.Fatalf("a notification has no reply, and each call has one: %q", got)
	}
	var reply struct {
		ID    any `json:"id"`
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.ID != float64(7) || reply.Error.Code != serverError || !strings.Contains(reply.Error.Message, "doesn't recognize") {
		t.Fatalf("%+v", reply)
	}
}

func TestADaemonThatIsDownFailsTheCallNotTheAgent(t *testing.T) {
	var out bytes.Buffer
	ticket := Ticket{Session: "ses_A", Secret: "x", Socket: filepath.Join(shortDir(t), "gone")}
	err := Relay(context.Background(), ticket, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), &out)
	if err != nil || !strings.Contains(out.String(), "isn't answering") {
		t.Fatalf("%v: %s", err, out.String())
	}
}

func TestEveryToolHasAReasonOrAHandler(t *testing.T) {
	seen := map[string]bool{}
	for _, tool := range tools {
		if seen[tool.name] {
			t.Errorf("%s twice", tool.name)
		}
		seen[tool.name] = true
		if (tool.run == nil) == (tool.refused == "") {
			t.Errorf("%s: a tool either works or says why not", tool.name)
		}
		var schema map[string]any
		if err := json.Unmarshal([]byte(tool.schema), &schema); err != nil || schema["type"] != "object" {
			t.Errorf("%s: %v", tool.name, err)
		}
		if tool.run != nil && schema["additionalProperties"] != false {
			t.Errorf("%s takes anything it is given", tool.name)
		}
	}
}

func TestDecodeRefusesWhatItDoesntKnow(t *testing.T) {
	var in struct {
		To string `json:"to"`
	}
	if err := decode(json.RawMessage(`{"to":"a","from":"b"}`), &in); err == nil {
		t.Fatal("took a field it doesn't know")
	}
	if err := decode(nil, &in); err != nil {
		t.Fatal(err)
	}
}

// The schedule tools are for native sessions, and the bridge for wrapped ones. Neither
// list is any use to the other, and the gate being shut has nothing to do with them.
func TestScheduleToolsArentOnTheBridge(t *testing.T) {
	for _, tool := range tools {
		if strings.Contains(tool.name, "schedule") {
			t.Fatalf("%s is on the bridge", tool.name)
		}
	}
	for _, tool := range scheduleTools {
		for _, other := range tools {
			if other.name == tool.name {
				t.Fatalf("%s is on both", tool.name)
			}
		}
	}
}

// BR-11. A wrapped agent keeps its own browser (D53): nothing the bridge carries, or
// could be asked for, is a browser or computer-use tool.
func TestTheBridgeCarriesNoBrowser(t *testing.T) {
	for _, name := range Tools() {
		l := strings.ToLower(name)
		for _, word := range []string{"browser", "navigate", "click", "screenshot", "computer", "page"} {
			if strings.Contains(l, word) {
				t.Errorf("the bridge carries %q", name)
			}
		}
	}
}
