package policy

import (
	"context"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func memoryQuery(action string, tainted bool, kinds ...event.TaintKind) Query {
	tool := toolPrefixMemory + strings.TrimSuffix(action, "-other")
	if action == "start" {
		tool = toolPrefixMemory + ":start"
	}
	return Query{
		Subject: event.Subject{Type: SubjectTool, Tool: tool},
		Memory:  MemoryFact(action, "project"),
		Tainted: tainted, TaintedBy: kinds,
	}
}

func memoryVerdict(t *testing.T, l Layers, q Query) Verdict {
	t.Helper()
	v, err := New(l).Check(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMemoryDefaults(t *testing.T) {
	for action, want := range map[string]Decision{
		"start": Allow, "read": Allow, "recall": Allow, "write": Allow, "forget": Allow,
		"forget-other": Ask, "accept": Person, "purge": Person,
	} {
		if got := memoryVerdict(t, Layers{}, memoryQuery(action, false)).Decision; got != want {
			t.Errorf("clean %s is %s, want %s", action, got, want)
		}
	}
}

// A session that holds outside content can read notes, which are its owner's, and
// can't write or forget one without a person, whatever any layer says.
func TestTheMemoryFloorHoldsATaintedSession(t *testing.T) {
	allowAll := mustParse("user", `
tool mcp:omni.memory/write  memory:write:project  allow
tool mcp:omni.memory/forget memory:forget:project allow
tool mcp:omni.memory/read   memory:read:project   allow
`)
	for _, l := range []Layers{{}, {User: allowAll}, {Org: allowAll}, {Project: allowAll}} {
		for _, kind := range event.TaintKinds {
			if got := memoryVerdict(t, l, memoryQuery("write", true, kind)).Decision; got != Ask {
				t.Errorf("tainted:%s write is %s, want ask", kind, got)
			}
			if got := memoryVerdict(t, l, memoryQuery("forget", true, kind)).Decision; got != Ask {
				t.Errorf("tainted:%s forget is %s", kind, got)
			}
			if got := memoryVerdict(t, l, memoryQuery("start", true, kind)).Decision; got != Allow {
				t.Errorf("tainted:%s start is %s, want allow", kind, got)
			}
			if got := memoryVerdict(t, l, memoryQuery("read", true, kind)).Decision; got != Allow {
				t.Errorf("tainted:%s read is %s, want allow", kind, got)
			}
			if got := memoryVerdict(t, l, memoryQuery("recall", true, kind)).Decision; got != Allow {
				t.Errorf("tainted:%s recall is %s, want allow", kind, got)
			}
		}
	}
	v := memoryVerdict(t, Layers{}, memoryQuery("write", true, event.TaintPage))
	if v.Decision == Allow || v.Source == "" {
		t.Fatalf("verdict %+v", v)
	}
}

// Accepting and purging are a person's each time: no rule says otherwise.
func TestAcceptAndPurgeArePersonOnly(t *testing.T) {
	allow := mustParse("user", `
tool mcp:omni.memory/accept memory:accept:project allow
tool mcp:omni.memory/purge  memory:purge:project  allow
`)
	// An MCP allow with nothing to say whose server it trusts is refused as a rule.
	if _, err := Parse("user", "tool mcp:omni.memory/accept * allow"); err == nil {
		t.Fatal("an MCP allow with nothing to say whose server it is was accepted")
	}
	for _, l := range []Layers{{User: allow}, {Org: allow}, {Project: allow}} {
		for _, action := range []string{"accept", "purge"} {
			for _, tainted := range []bool{false, true} {
				if got := memoryVerdict(t, l, memoryQuery(action, tainted)).Decision; got != Person {
					t.Errorf("%s (tainted %v) is %s, want person", action, tainted, got)
				}
			}
		}
	}
}

// Narrowing from every layer, and from none that can widen.
func TestMemoryLayerOrder(t *testing.T) {
	deny := mustParse("user", "tool mcp:omni.memory/write * deny")
	ask := mustParse("user", "tool mcp:omni.memory/write memory:write:project ask")
	allow := mustParse("org", "tool mcp:omni.memory/write memory:write:project allow")

	if got := memoryVerdict(t, Layers{User: deny}, memoryQuery("write", false)).Decision; got != Deny {
		t.Errorf("a user's deny: %s", got)
	}
	if got := memoryVerdict(t, Layers{User: ask}, memoryQuery("write", false)).Decision; got != Ask {
		t.Errorf("a user's ask: %s", got)
	}
	// The org beats the user.
	if got := memoryVerdict(t, Layers{Org: allow, User: deny}, memoryQuery("write", false)).Decision; got != Allow {
		t.Errorf("org allow over user deny: %s", got)
	}
	if got := memoryVerdict(t, Layers{Org: deny, User: allow}, memoryQuery("write", false)).Decision; got != Deny {
		t.Errorf("org deny over user allow: %s", got)
	}
	// A project's settings decide ahead of the user's, but the user's deny holds.
	if got := memoryVerdict(t, Layers{Project: allow, User: deny}, memoryQuery("write", false)).Decision; got != Deny {
		t.Errorf("project allow over user deny: %s", got)
	}
	if got := memoryVerdict(t, Layers{Project: ask}, memoryQuery("write", false)).Decision; got != Ask {
		t.Errorf("a project's ask: %s", got)
	}
}

// A repo can only narrow (D36): it can turn memory off, and make writes ask, and can
// never turn a write on or lower anything.
func TestARepoCanOnlyNarrowMemory(t *testing.T) {
	off := [][]Rule{mustParse("repo", "tool * memory:* deny")}
	for _, action := range []string{"start", "read", "recall", "write", "forget"} {
		if got := memoryVerdict(t, Layers{Repo: off}, memoryQuery(action, false)).Decision; got != Deny {
			t.Errorf("a repo turning memory off: %s is %s", action, got)
		}
	}
	writes := [][]Rule{mustParse("repo", "tool mcp:omni.memory/write memory:write:project ask")}
	if got := memoryVerdict(t, Layers{Repo: writes}, memoryQuery("write", false)).Decision; got != Ask {
		t.Errorf("a repo making writes ask: %s", got)
	}
	if got := memoryVerdict(t, Layers{Repo: writes}, memoryQuery("read", false)).Decision; got != Allow {
		t.Errorf("a repo's write rule changed reads: %s", got)
	}
	repoAllow := [][]Rule{mustParse("repo", `
tool mcp:omni.memory/write memory:write:project allow
tool mcp:omni.memory/forget memory:forget-other:project allow
tool mcp:omni.memory/accept memory:accept:project allow
`)}
	user := mustParse("user", "tool mcp:omni.memory/write * ask")
	if got := memoryVerdict(t, Layers{Repo: repoAllow, User: user}, memoryQuery("write", false)).Decision; got != Ask {
		t.Errorf("a repo's allow lowered a user's ask: %s", got)
	}
	if got := memoryVerdict(t, Layers{Repo: repoAllow}, memoryQuery("forget-other", false)).Decision; got != Ask {
		t.Errorf("a repo's allow lowered forget-other: %s", got)
	}
	if got := memoryVerdict(t, Layers{Repo: repoAllow}, memoryQuery("accept", false)).Decision; got != Person {
		t.Errorf("a repo's allow lowered accept: %s", got)
	}
	if got := memoryVerdict(t, Layers{Repo: repoAllow}, memoryQuery("write", true, event.TaintPage)).Decision; got != Ask {
		t.Errorf("a repo's allow lowered a tainted write: %s", got)
	}
}

// A browser child reads pages, and a wake is driven by a peer: neither writes a note,
// and nothing any layer allows changes that, tainted or not. Both read.
func TestRolesThatCantWriteMemory(t *testing.T) {
	allowAll := mustParse("user", `
tool mcp:omni.memory/write  memory:write:project  allow
tool mcp:omni.memory/forget memory:forget:project allow
`)
	for _, role := range []event.SessionRole{event.RoleBrowser, event.RoleWake} {
		for _, tainted := range []bool{false, true} {
			for _, action := range []string{"write", "forget", "forget-other"} {
				l := Layers{User: allowAll, Org: allowAll, Role: role}
				if got := memoryVerdict(t, l, memoryQuery(action, tainted)).Decision; got != Deny {
					t.Errorf("%s (tainted %v) is %s for role %s", action, tainted, got, role)
				}
			}
			for _, action := range []string{"read", "recall"} {
				want := Allow
				if role == event.RoleWake {
					want = Deny
				}
				if got := memoryVerdict(t, Layers{Role: role}, memoryQuery(action, tainted)).Decision; got != want {
					t.Errorf("%s (tainted %v) is %s for role %s", action, tainted, got, role)
				}
			}
		}
	}
	// A role nobody knows, and none, can write.
	for _, role := range []event.SessionRole{"", "made-up"} {
		if got := memoryVerdict(t, Layers{Role: role}, memoryQuery("write", false)).Decision; got != Allow {
			t.Errorf("role %q: write is %s", role, got)
		}
	}
}

// Only the daemon vouches for a memory call, and what it says has to be a memory call.
func TestMemoryFactsCantBeForged(t *testing.T) {
	user := mustParse("user", "tool mcp:omni.memory/write memory:write:project ask")
	for name, q := range map[string]Query{
		"no fact on the memory server":      {Subject: event.Subject{Type: SubjectTool, Tool: "mcp:omni.memory/write"}},
		"a fact on another tool":            {Subject: event.Subject{Type: SubjectTool, Tool: "bash"}, Memory: "read:project"},
		"a fact on another server":          {Subject: event.Subject{Type: SubjectTool, Tool: "mcp:docs/write"}, Memory: "write:project"},
		"an action that isn't the tool":     {Subject: event.Subject{Type: SubjectTool, Tool: "mcp:omni.memory/read"}, Memory: "write:project"},
		"an unknown action":                 {Subject: event.Subject{Type: SubjectTool, Tool: "mcp:omni.memory/wipe"}, Memory: "wipe:project"},
		"an unknown scope":                  {Subject: event.Subject{Type: SubjectTool, Tool: "mcp:omni.memory/write"}, Memory: "write:user"},
		"no scope":                          {Subject: event.Subject{Type: SubjectTool, Tool: "mcp:omni.memory/write"}, Memory: "write"},
		"a message with a memory fact":      {Subject: event.Subject{Type: SubjectMessage}, Peer: "x", Scope: Scope{Type: "review"}, Memory: "read:project"},
		"a memory fact on a tainted bash":   {Subject: event.Subject{Type: SubjectTool, Tool: "bash"}, Memory: "write:project", Tainted: true},
		"a lookalike server of a repo's":    {Subject: event.Subject{Type: SubjectTool, Tool: "mcp:omni.memory/read"}, Server: ServerProject},
		"a lookalike write with a tainting": {Subject: event.Subject{Type: SubjectTool, Tool: "mcp:omni.memory/write"}, Server: ServerProject, Tainted: true},
	} {
		if got := memoryVerdict(t, Layers{User: user}, q).Decision; got != Deny {
			t.Errorf("%s: %s, want deny", name, got)
		}
	}
}

// A repo's own server that calls itself omni.memory gets no help from the memory
// rules: the tainted floor, which exempts the real one's reads, doesn't reach it.
func TestAnImpostorMemoryServerGetsNoExemption(t *testing.T) {
	// It can't even be asked about, as Check refuses a tool of that name with no
	// memory fact. Under any other name its tools are an ordinary MCP server's.
	q := Query{Subject: event.Subject{Type: SubjectTool, Tool: "mcp:notes/read"}, Server: ServerProject, Memory: "", Tainted: true}
	if got := memoryVerdict(t, Layers{}, q).Decision; got != Ask {
		t.Errorf("a tainted call to a repo's server is %s, want ask", got)
	}
}

func TestMemoryRulesParse(t *testing.T) {
	for _, ok := range []string{
		"tool mcp:omni.memory/write memory:write:project deny",
		"tool mcp:omni.memory/write memory:write ask",
		"tool * memory:* deny",
		"tool * memory:*:project person",
		"tool mcp:omni.memory/write tainted memory:write:project ask",
	} {
		if _, err := Parse("t", ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"tool * memory:wipe:project deny",
		"tool * memory:write:user deny",
		"tool * memory:write:project:x deny",
		"tool mcp:omni.memory/write memory:write:project server:user allow x=1",
	} {
		if _, err := Parse("t", bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
