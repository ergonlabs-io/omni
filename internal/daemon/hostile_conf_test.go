package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

// A hostile repo may cost a session somewhere else this much, or this many times
// what a create takes here with no hostile repo around, whichever is more. A busy
// machine slows both, so the second one is what keeps load from failing the test.
const (
	unrelatedCreateBudget = 100 * time.Millisecond
	unrelatedCreateFactor = 5
)

// stalledCreateFactor is how far past the budget one create may go. A lock held
// through the hostile create stalls only the first create behind it, which the
// best of five can't see.
const stalledCreateFactor = 10

// creates times five session.creates, and gives the fastest and the slowest.
func creates(t *testing.T, ctx context.Context, c *api.Client, path, prefix string) (best, worst time.Duration) {
	t.Helper()
	best = time.Hour
	for i := 0; i < 5; i++ {
		t0 := time.Now()
		key := fmt.Sprintf("%s%d", prefix, i)
		if err := c.Call(ctx, "session.create", api.CreateSessionParams{ClientMsgID: key, Path: path}, nil); err != nil {
			t.Fatal(err)
		}
		took := time.Since(t0)
		best, worst = min(best, took), max(worst, took)
	}
	return best, worst
}

func dialT(t *testing.T, home, name string) *api.Client {
	t.Helper()
	c, _, err := api.Dial(context.Background(), PathsFor(home).Socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: name}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// A file as full of rules as the size cap lets it be.
func hostileConf(t *testing.T, repo string, entry func(i int) string) int {
	t.Helper()
	var b strings.Builder
	b.WriteString("read_only = [\n")
	n := 0
	for ; ; n++ {
		line := fmt.Sprintf("%q,\n", entry(n))
		if b.Len()+len(line)+2 > 1<<20 {
			break
		}
		b.WriteString(line)
	}
	b.WriteString("]\n")
	if err := os.WriteFile(filepath.Join(repo, ".omni.conf"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return n
}

// testHostileConf starts a session in a hostile repo and, while that runs, others
// somewhere else, which mustn't notice. The hostile one ends up small.
func testHostileConf(t *testing.T, entry func(int) string) {
	home := testHome(t)
	repo, clean := t.TempDir(), t.TempDir()
	n := hostileConf(t, repo, entry)
	start(t, home)
	evil, other := dialT(t, home, "evil"), dialT(t, home, "other")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	quiet, _ := creates(t, ctx, other, clean, "quiet")
	budget := max(unrelatedCreateBudget, unrelatedCreateFactor*quiet)

	done := make(chan error, 1)
	var hostile api.SessionResult
	begin := time.Now()
	go func() {
		done <- evil.Call(ctx, "session.create", api.CreateSessionParams{ClientMsgID: "k", Path: repo}, &hostile)
	}()

	// One slow create can be the machine's doing. All of them can't.
	best, worst := creates(t, ctx, other, clean, "k")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	t.Logf("%d rules: hostile create took %v, unrelated create %v to %v against %v alone, %d folders, %d log entries",
		n, time.Since(begin).Round(time.Millisecond), best.Round(time.Microsecond), worst.Round(time.Microsecond), quiet.Round(time.Microsecond), len(hostile.Session.Folders), hostile.Session.LastSeq)
	if best > budget {
		t.Errorf("a repo's .omni.conf held up another project's session.create for %v, past %v", best, budget)
	}
	if worst > stalledCreateFactor*budget {
		t.Errorf("a repo's .omni.conf stalled another project's session.create for %v, past %v", worst, stalledCreateFactor*budget)
	}
	if len(hostile.Session.Folders) > 1001 {
		t.Errorf("the session keeps %d folders", len(hostile.Session.Folders))
	}
	// One for the rules, and one saying this home has no model to run the session on.
	if hostile.Session.LastSeq > 2 {
		t.Errorf("the ignored rules took %d log entries", hostile.Session.LastSeq)
	}
}

func TestTrustHostileConfIgnoredEntries(t *testing.T) {
	testHostileConf(t, func(i int) string { return fmt.Sprintf("../%d", i) })
}

func TestTrustHostileConfManyFolders(t *testing.T) {
	testHostileConf(t, func(i int) string { return fmt.Sprintf("%d", i) })
}

func TestTrustHostileConfTooDeepRules(t *testing.T) {
	deep := strings.Repeat("a/", 500)
	testHostileConf(t, func(i int) string { return fmt.Sprintf("%s%d", deep, i) })
}

func TestTrustHostileConfDeepRules(t *testing.T) {
	deep := strings.Repeat("a/", 31)
	testHostileConf(t, func(i int) string { return fmt.Sprintf("%s%d", deep, i) })
}

// Through the API, the same folder is read-only whichever way a session came to it.
func TestTrustGrantedFolderKeepsItsReadOnlyRules(t *testing.T) {
	home := testHome(t)
	work, other := folder(t), folder(t)
	secrets := mkdirs(t, filepath.Join(other, "secrets"))
	writeRule(t, other, "secrets")
	start(t, home)
	c := dialT(t, home, "c")
	ctx := context.Background()

	var direct api.SessionResult
	if err := c.Call(ctx, "session.create", api.CreateSessionParams{ClientMsgID: "d", Path: other}, &direct); err != nil {
		t.Fatal(err)
	}
	var s api.SessionResult
	if err := c.Call(ctx, "session.create", api.CreateSessionParams{ClientMsgID: "s", Path: work}, &s); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(ctx, "session.grantFolder", api.GrantFolderParams{SessionID: s.Session.ID, ClientMsgID: "g", Path: other, Access: event.AccessRW}, nil); err != nil {
		t.Fatal(err)
	}
	var got api.SessionResult
	if err := c.Call(ctx, "session.get", api.SessionRef{SessionID: s.Session.ID}, &got); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(secrets, "key")
	da, _ := project.Access(direct.Session.Folders, key)
	ga, _ := project.Access(got.Session.Folders, key)
	if da != event.AccessRO || ga != event.AccessRO {
		t.Errorf("started there %q, granted %q, in %v", da, ga, got.Session.Folders)
	}
}
