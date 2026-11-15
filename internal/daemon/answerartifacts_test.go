package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// Exercise the real relay, remote inbox, native loop and ledger with scripted
// replay backends. Only the first contract ask may reach the producer's model.
func TestRepeatedContractAcrossDevicesUsesArtifactWithoutModelCall(t *testing.T) {
	t.Setenv("TMPDIR", "/tmp")
	t.Setenv("HOME", t.TempDir())
	r := runRelay(t, "", "")
	fd, bd := pairedDevice(t, "front-box"), pairedDevice(t, "back-box")
	pairDevices(t, r.origin, fd, bd)
	first, repeat := newRelease(), newRelease()
	defer first.open()
	defer repeat.open()
	const answer = "Contract: orders return 201."
	back := startPeerNode(t, bd, r.origin, "peer front-box ask:orders allow\npeer front-box answer:orders allow\n", true, func(body string) replaybackend.Exchange {
		found := remoteArrived.FindAllStringSubmatch(body, -1)
		if len(found) > 0 {
			if answered(body) {
				return text("contract answered")
			}
			last := found[len(found)-1]
			return toolCall("message", map[string]any{"to": last[2], "type": "answer", "reply_to": last[1], "text": answer})
		}
		first.wait()
		return text("ready")
	}, func(c *api.Config) {
		c.ProjectArtifacts = artifacts.NewProjectStore(bd.home)
		c.Spend = breaker.OpenDay(filepath.Join(bd.home, "spend"))
	})
	var backendAddr string
	front := startPeerNode(t, fd, r.origin, "peer back-box ask:orders allow\npeer back-box answer:orders allow\n", true, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "served this from artifact"):
			return text("received saved contract")
		case strings.Contains(body, "repeat-contract"):
			return text("waiting for the repeated answer")
		case strings.Contains(body, answer):
			repeat.wait()
			return toolCallAs("repeat", "message", map[string]any{"to": backendAddr, "type": "ask", "topic": "orders", "text": "repeat-contract"})
		case strings.Contains(body, "first-contract"):
			return text("waiting for the first answer")
		}
		return toolCallAs("first", "message", map[string]any{"to": backendAddr, "type": "ask", "topic": "orders", "text": "first-contract"})
	})
	waitConnected(t, front.link, back.link)
	backend, addr := back.session(t, "backend", "warm up")
	backendAddr = as(t, addr, "back-box")
	frontend, _ := front.session(t, "frontend", "agree orders")
	back.waitFor(t, backend, peerMessageOfType("ask"))
	first.open()
	back.waitFor(t, backend, func(entries []event.Entry) bool { return countNotices(entries, loop.NoticeTurnCompleted) == 2 })
	before := len(back.backend.Requests())
	usageBefore := countModelUsage(back.entries(t, backend))
	ledgerBefore := artifactLedgerFiles(t, filepath.Join(bd.home, "spend"))
	if usageBefore == 0 || len(ledgerBefore) == 0 {
		t.Fatal("live answer made no ledger entries to compare")
	}
	repeat.open()
	front.waitFor(t, frontend, func(entries []event.Entry) bool {
		for _, m := range peerMessagesOn(entries) {
			if strings.Contains(string(m.Body), `"artifact":`) {
				return true
			}
		}
		return false
	})
	front.waitFor(t, frontend, func(entries []event.Entry) bool { return front.modelSaw("served this from artifact") })
	if got := len(back.backend.Requests()); got != before {
		t.Fatalf("producer model calls: %d -> %d", before, got)
	}
	if got := countModelUsage(back.entries(t, backend)); got != usageBefore {
		t.Fatalf("ledger entries: %d -> %d", usageBefore, got)
	}
	if after := artifactLedgerFiles(t, filepath.Join(bd.home, "spend")); !reflect.DeepEqual(ledgerBefore, after) {
		t.Fatal("cached answer changed the day ledger")
	}
	if got := len(peerMessagesOn(back.entries(t, backend))); got != 1 {
		t.Fatalf("producer received %d asks", got)
	}
}

func countModelUsage(entries []event.Entry) int {
	n := 0
	for _, e := range entries {
		if u, ok := e.Item.Body.(event.Usage); ok && u.Scope == loop.ModelCallScope {
			n++
		}
	}
	return n
}

func artifactLedgerFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range names {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(name)] = string(content)
	}
	return out
}
