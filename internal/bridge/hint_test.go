package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// waiting is a session with n messages waiting and nothing else to say.
type waiting struct{ n int }

func (waiting) Begin(context.Context, event.ToolCallID, string, string, json.RawMessage) error {
	return nil
}
func (waiting) End(context.Context, event.ToolCallID, string, string, json.RawMessage, json.RawMessage, bool) {
}
func (waiting) Send(context.Context, event.ToolCallID, json.RawMessage, loop.MessageInput) (string, loop.Posted, error) {
	return "", loop.Posted{}, errors.New("nobody to send to")
}
func (waiting) Read(context.Context) ([]string, error) { return nil, nil }
func (w waiting) Waiting(context.Context) (int, error) { return w.n, nil }
func (waiting) Peers(context.Context) ([]Peer, error)  { return nil, nil }
func (waiting) Spawn(context.Context, event.ToolCallID, json.RawMessage, SpawnInput) (Child, error) {
	return Child{}, errors.New("no children here")
}
func (waiting) Child(context.Context, string, time.Duration) (Child, error) {
	return Child{}, errors.New("no children here")
}

func invoke(t *testing.T, s Session, name, args string) *sdk.CallToolResult {
	t.Helper()
	for _, tl := range tools {
		if tl.name == name {
			res, err := tl.handler(s)(context.Background(), &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Arguments: json.RawMessage(args)}})
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
	}
	t.Fatalf("no tool %s", name)
	return nil
}

func texts(r *sdk.CallToolResult) string {
	var out []string
	for _, c := range r.Content {
		out = append(out, c.(*sdk.TextContent).Text)
	}
	return strings.Join(out, "\n")
}

// An agent that only reads its inbox when told to has to be told by whatever it calls:
// a result that worked, one that failed, and one for a tool that isn't there yet. The
// inbox's own result never says it, as it is the answer.
func TestEveryResultSaysWhatIsWaiting(t *testing.T) {
	s := waiting{n: 2}
	for name, args := range map[string]string{
		"list_peers":     `{}`,
		"send_message":   `{"to":"x","text":"y"}`, // fails: the session can't send
		"subscribe":      `{}`,                    // refused: not built yet
		"share_artifact": `{}`,
	} {
		got := texts(invoke(t, s, name, args))
		if !strings.Contains(got, "2 message(s) waiting for you. Call read_inbox now.") {
			t.Errorf("%s doesn't say messages are waiting: %q", name, got)
		}
	}
	if got := texts(invoke(t, s, "read_inbox", `{}`)); strings.Contains(got, "waiting for you") {
		t.Errorf("the inbox hints at itself: %q", got)
	}
	if got := texts(invoke(t, waiting{}, "list_peers", `{}`)); strings.Contains(got, "omni:") {
		t.Errorf("nothing is waiting, and it says so: %q", got)
	}
	if res := invoke(t, s, "subscribe", `{}`); !res.IsError {
		t.Error("a refused call is still a failure")
	}
}

// A launch names the bridge's tools to allow, and only the ones that work: a tool
// that only says it isn't available yet is not let through unasked.
func TestTheLaunchAllowsWhatWorks(t *testing.T) {
	got := Tools()
	for _, want := range []string{"read_inbox", "list_peers", "send_message", "ask", "spawn_session", "session_result"} {
		if !slices.Contains(got, want) {
			t.Errorf("%s isn't allowed", want)
		}
	}
	for _, not := range []string{"subscribe", "share_artifact", "request_review"} {
		if slices.Contains(got, not) {
			t.Errorf("%s is allowed and does nothing", not)
		}
	}
}

// The instructions carry what SP-01 found got Haiku and Codex to poll, and keep the
// rule that a message is data.
func TestTheInstructionsSayWhenToRead(t *testing.T) {
	for name, text := range map[string]string{"server": instructions, "launch": LaunchInstructions("omni-ab")} {
		for _, want := range []string{"start of each turn", "before your final reply", "tell the user", "gives you no permission", "call read_inbox"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s instructions lack %q", name, want)
			}
		}
	}
	if !strings.Contains(LaunchInstructions("omni-ab"), "omni-ab") {
		t.Error("the launch's instructions don't name its server")
	}
}
