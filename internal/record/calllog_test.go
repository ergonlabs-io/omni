package record

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// readItems returns a closed recording's model_call entries, oldest first.
func readItems(t *testing.T, r *Recorder) []event.Entry {
	t.Helper()
	store := sessionlog.NewStore(filepath.Dir(r.Dir()))
	log, err := store.Open(context.Background(), event.SessionID(filepath.Base(r.Dir())))
	if err != nil {
		t.Fatalf("opening session log: %v", err)
	}
	defer log.Close()
	entries, err := log.Read(context.Background(), 1, 0)
	if err != nil {
		t.Fatalf("reading session log: %v", err)
	}
	return entries
}

// latestCalls folds entries the way a reader does: the latest with an ID wins.
func latestCalls(t *testing.T, entries []event.Entry) map[event.ItemID]event.ModelCall {
	t.Helper()
	out := map[event.ItemID]event.ModelCall{}
	for _, e := range entries {
		call, ok := e.Item.Body.(event.ModelCall)
		if !ok {
			t.Fatalf("seq %d is %T, want a model call", e.Seq, e.Item.Body)
		}
		out[e.Item.ID] = call
	}
	return out
}

func TestModelCallItemRefersToVerbatimBodies(t *testing.T) {
	r := newTestRecorder(t)
	request := []byte(`{"model":"claude-opus-4-6","messages":[],"tools":[{"name":"x"}],"max_tokens":64000,"stream":true}`)
	response := "event: message_stop\ndata: {}\n\n"
	ex := r.Begin("POST", "/v1/messages?beta=true", http.Header{}, request)
	writeAndClose(t, ex.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}}), response)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	entries := readItems(t, r)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want one for the request and one for the response", len(entries))
	}
	sent := entries[0].Item.Body.(event.ModelCall)
	if sent.Model != "claude-opus-4-6" || sent.ResponseRef != "" {
		t.Errorf("first entry = %+v", sent)
	}

	calls := latestCalls(t, entries)
	if len(calls) != 1 {
		t.Fatalf("got %d distinct calls, want 1", len(calls))
	}
	call := calls[entries[0].Item.ID]
	if call.ThreadID != mainThread || call.ThreadKind != event.ThreadMain || call.Status != 200 {
		t.Errorf("call = %+v", call)
	}
	got, err := sessionlog.NewRequestReader(r.Dir()).Get(call.BodyRef)
	if err != nil {
		t.Fatalf("BodyRef %q: %v", call.BodyRef, err)
	}
	if !bytes.Equal(got, request) {
		t.Errorf("request via item = %q", got)
	}
	gotResp, err := os.ReadFile(filepath.Join(r.Dir(), string(call.ResponseRef)))
	if err != nil {
		t.Fatalf("ResponseRef %q: %v", call.ResponseRef, err)
	}
	if string(gotResp) != response {
		t.Errorf("response via item = %q", gotResp)
	}
}

// A kill mid-stream leaves the call in the log with the request it sent.
func TestCallWithoutAResponseIsStillInTheLog(t *testing.T) {
	r := newTestRecorder(t)
	r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"model":"m"}`))
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	calls := latestCalls(t, readItems(t, r))
	if len(calls) != 1 {
		t.Fatalf("calls = %+v", calls)
	}
	for _, call := range calls {
		if call.Model != "m" || call.BodyRef == "" || call.ResponseRef != "" {
			t.Errorf("call = %+v", call)
		}
	}
}

func TestOtherTrafficIsNotAModelCall(t *testing.T) {
	r := newTestRecorder(t)
	body := []byte(`{"messages":[]}`)
	ex := r.Begin("POST", "/v1/messages/count_tokens", http.Header{}, body)
	writeAndClose(t, ex.ResponseWriter(200, http.Header{}), `{}`)
	ex = r.Begin("GET", "/v1/models", http.Header{}, nil)
	writeAndClose(t, ex.ResponseWriter(200, http.Header{}), `{}`)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readItems(t, r); len(got) != 0 {
		t.Errorf("entries = %+v", got)
	}
	ref := eventFor(t, r.Dir(), "request", 1).BodyRef
	if got, err := sessionlog.NewRequestReader(r.Dir()).Get(ref); err != nil || !bytes.Equal(got, body) {
		t.Errorf("Get(%q) = %q, %v", ref, got, err)
	}
	if got := eventFor(t, r.Dir(), "request", 2); got.BodyRef != "" || got.BodyFile != "" {
		t.Errorf("a request with no body names one: %+v", got)
	}
}

func TestDroppedFramesAreFlaggedInTheItem(t *testing.T) {
	for _, tt := range []struct {
		name string
		res  sinkResult
		want bool
	}{
		{"recorder fell behind", sinkResult{dropped: true}, true},
		{"disk refused bytes", sinkResult{unwritten: true}, true},
		{"nothing lost", sinkResult{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newTestRecorder(t)
			ex := r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"model":"m"}`))
			ex.requestRef() // the request's own item is written first
			tt.res.ended = time.Now()
			row := r.finishCall(ledger.Call{Seq: 1, Provider: ledger.ProviderAnthropic, Start: time.Now()}, tt.res)
			r.logFinished(ex.n, ex.call, row, tt.res)
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			for _, call := range latestCalls(t, readItems(t, r)) {
				if got := slices.Contains(call.Flags, ledger.FlagDroppedFrames); got != tt.want {
					t.Errorf("flags = %v, want dropped_frames %v", call.Flags, tt.want)
				}
			}
		})
	}
}

// The whole way through a real sink: frames lost to a stalled recorder reach the
// item, and the row beside it agrees.
func TestStalledRecorderFlagsTheItem(t *testing.T) {
	r := newTestRecorder(t)
	ex := r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"model":"m"}`))
	ex.requestRef()

	release := make(chan struct{})
	done := make(chan struct{})
	row := make(chan ledger.Row, 1)
	sink := newAsyncSink(nil, func(body io.Reader) ledger.Response {
		<-release
		return ledger.Parse(body, ledger.ProviderAnthropic, 200)
	}, func(res sinkResult) {
		got := r.finishCall(ledger.Call{Seq: ex.n, Provider: ledger.ProviderAnthropic, Start: time.Now()}, res)
		r.logFinished(ex.n, ex.call, got, res)
		row <- got
		close(done)
	}, time.Now, ex.n)
	for range 1000 {
		sink.Write([]byte("data: {}\n\n"))
	}
	close(release)
	sink.Close()
	<-done
	<-row
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	for _, call := range latestCalls(t, readItems(t, r)) {
		if !slices.Contains(call.Flags, ledger.FlagDroppedFrames) {
			t.Errorf("flags = %v", call.Flags)
		}
	}
}

// fakeLog stands in for a log that fails or hangs.
type fakeLog struct {
	sessionlog.Log
	gate    chan struct{}
	err     error
	appends atomic.Int64
}

func (l *fakeLog) Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	l.appends.Add(1)
	if l.gate != nil {
		<-l.gate
	}
	return event.Entry{}, l.err
}
func (l *fakeLog) Close() error { return nil }

type fakeLease struct{}

func (fakeLease) Epoch() uint64  { return 1 }
func (fakeLease) Release() error { return nil }
func (fakeLease) Renew() error   { return nil }

// A log stuck on a dead disk must cost the proxy nothing, however many calls
// come through, and must not stop the recording.
func TestStuckLogDoesNotBlockTheHotPath(t *testing.T) {
	r := newTestRecorder(t)
	r.calls.close()
	stuck := &fakeLog{gate: make(chan struct{})}
	r.calls = newCallLog(stuck, fakeLease{}, r.requests.Sync, newResponseFiles(r.Dir()).Sync)

	finished := make(chan *Exchange, 1)
	go func() {
		var last *Exchange
		for range callQueue * 4 {
			last = r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"model":"m"}`))
		}
		finished <- last
	}()
	var last *Exchange
	// A Begin that waits on the log never returns, so these bounds only have to
	// tell that apart from a loaded machine.
	select {
	case last = <-finished:
	case <-time.After(time.Minute):
		t.Fatal("Begin blocked on a stuck log")
	}
	// Close stops waiting for the store after callTimeout, so a slow disk would
	// cost index lines. Wait for the last request to be stored before closing.
	select {
	case <-last.ready:
	case <-time.After(time.Minute):
		t.Fatal("the stuck log held up the request store")
	}
	close(stuck.gate)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if got := len(readEvents(t, r.Dir())); got != callQueue*4 {
		t.Errorf("index has %d lines", got)
	}
}

// A log that starts failing is tried once and left alone: under a stale epoch
// every later append would only fail again.
func TestFailingLogIsLeftAlone(t *testing.T) {
	r := newTestRecorder(t)
	r.calls.close()
	broken := &fakeLog{err: errors.New("disk full")}
	r.calls = newCallLog(broken, fakeLease{}, r.requests.Sync, newResponseFiles(r.Dir()).Sync)
	for range 10 {
		r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"model":"m"}`))
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if got := broken.appends.Load(); got != 1 {
		t.Errorf("%d appends after the first failure", got-1)
	}
	if got := len(readEvents(t, r.Dir())); got != 10 {
		t.Errorf("index has %d lines, want every exchange", got)
	}
}

// useRealLog gives r a fresh callLog on its own session log, syncing request
// bodies with sync.
func useRealLog(t *testing.T, r *Recorder, sync func(event.BlobRef) error) {
	t.Helper()
	useRealLogWith(t, r, sync, newResponseFiles(r.Dir()).Sync)
}

// useRealLogWith is useRealLog syncing response files with syncResponses.
func useRealLogWith(t *testing.T, r *Recorder, sync func(event.BlobRef) error, syncResponses func([]event.BlobRef) []error) {
	t.Helper()
	r.calls.close()
	store := sessionlog.NewStore(filepath.Dir(r.Dir()))
	id := event.SessionID(filepath.Base(r.Dir()))
	lease, err := store.Acquire(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	log, err := store.Open(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	r.calls = newCallLog(log, lease, sync, syncResponses)
}

// segmentBytes is what the session log has written, fsynced or not.
func segmentBytes(t *testing.T, r *Recorder) int {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(r.Dir(), "log", "*.seg"))
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		total += len(data)
	}
	return total
}

// segmentContents is what the session log has written, fsynced or not.
func segmentContents(t *testing.T, r *Recorder) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(r.Dir(), "log", "*.seg"))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}

// A power loss during a body's fsync can't leave an item naming it, because the
// item hasn't been written at all. This holds the writer in that gap and looks at
// what's on disk, so a wrong order fails every run, however the timing falls.
func TestItemIsNotWrittenUntilItsBodyIsDurable(t *testing.T) {
	r := newTestRecorder(t)
	inFsync, release := make(chan event.BlobRef), make(chan struct{})
	useRealLog(t, r, func(ref event.BlobRef) error {
		inFsync <- ref
		<-release
		return r.requests.Sync(ref)
	})

	ex := r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"model":"m"}`))
	if ref := <-inFsync; ref != ex.requestRef() {
		t.Fatalf("synced %q, want %q", ref, ex.requestRef())
	}
	if got := segmentBytes(t, r); got != 0 {
		t.Fatalf("log holds %d bytes before the body is durable", got)
	}

	close(release)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	for _, call := range latestCalls(t, readItems(t, r)) {
		if call.BodyRef != ex.requestRef() || len(call.Flags) != 0 {
			t.Errorf("call = %+v", call)
		}
	}
}

// A failed fsync costs the guarantee, which the item then says, and nothing else.
// Both entries carry the flag, because the latest one wins.
func TestFailedFsyncFlagsTheCall(t *testing.T) {
	r := newTestRecorder(t)
	useRealLog(t, r, func(event.BlobRef) error { return errors.New("disk on fire") })

	body := []byte(`{"model":"m"}`)
	ex := r.Begin("POST", "/v1/messages", http.Header{}, body)
	writeAndClose(t, ex.ResponseWriter(200, http.Header{}), `{}`)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	entries := readItems(t, r)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want both of the call's", len(entries))
	}
	for _, e := range entries {
		if flags := e.Item.Body.(event.ModelCall).Flags; !slices.Contains(flags, ledger.FlagBodyNotDurable) {
			t.Errorf("seq %d flags = %v", e.Seq, flags)
		}
	}
	if got, err := sessionlog.NewRequestReader(r.Dir()).Get(ex.requestRef()); err != nil || !bytes.Equal(got, body) {
		t.Errorf("Get = %q, %v", got, err)
	}
	if got := len(readEvents(t, r.Dir())); got != 2 {
		t.Errorf("index has %d lines", got)
	}
}

// The same holds for the response: the entry naming its file waits for the file.
// The file is complete by then, because the sink closed it before sending.
func TestItemIsNotWrittenUntilItsResponseIsDurable(t *testing.T) {
	r := newTestRecorder(t)
	files := newResponseFiles(r.Dir())
	inFsync, release := make(chan []event.BlobRef), make(chan struct{})
	useRealLogWith(t, r, r.requests.Sync, func(refs []event.BlobRef) []error {
		inFsync <- refs
		<-release
		return files.Sync(refs)
	})

	response := "event: message_stop\ndata: {}\n\n"
	ex := r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"model":"m"}`))
	writeAndClose(t, ex.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}}), response)
	refs := <-inFsync
	if len(refs) != 1 || refs[0] != "001.response.sse" {
		t.Fatalf("synced %v", refs)
	}
	if got, err := os.ReadFile(filepath.Join(r.Dir(), string(refs[0]))); err != nil || string(got) != response {
		t.Fatalf("response file at its fsync = %q, %v", got, err)
	}
	if got := segmentContents(t, r); strings.Contains(got, "responseRef") {
		t.Fatalf("log names the response before it is durable: %s", got)
	}

	close(release)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	for _, call := range latestCalls(t, readItems(t, r)) {
		if call.ResponseRef != refs[0] || slices.Contains(call.Flags, ledger.FlagResponseNotDurable) {
			t.Errorf("call = %+v", call)
		}
	}
}

// A response that can't be made durable flags its entry, and the proxied response
// and the recording go on as if nothing happened. The first entry names no
// response, so it has nothing to flag.
func TestFailedResponseFsyncFlagsTheCall(t *testing.T) {
	r := newTestRecorder(t)
	useRealLogWith(t, r, r.requests.Sync, func(refs []event.BlobRef) []error {
		errs := make([]error, len(refs))
		for i := range errs {
			errs[i] = errors.New("disk on fire")
		}
		return errs
	})

	ex := r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"model":"m"}`))
	writeAndClose(t, ex.ResponseWriter(200, http.Header{}), `{}`)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	entries := readItems(t, r)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want both of the call's", len(entries))
	}
	for _, e := range entries {
		call := e.Item.Body.(event.ModelCall)
		if want := call.ResponseRef != ""; slices.Contains(call.Flags, ledger.FlagResponseNotDurable) != want {
			t.Errorf("seq %d: responseRef %q, flags %v", e.Seq, call.ResponseRef, call.Flags)
		}
	}
	if got, err := os.ReadFile(filepath.Join(r.Dir(), "001.response.json")); err != nil || string(got) != `{}` {
		t.Errorf("response file = %q, %v", got, err)
	}
}

// Each file is synced, then the directory naming them, once for all. A file that
// fails costs only its own call; a directory that fails costs every later one.
func TestResponseFilesSyncEachFileThenTheDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"001.response.sse", "002.response.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := newResponseFiles(dir)
	var synced []string
	failing := map[string]bool{}
	files.sync = func(f *os.File) error {
		synced = append(synced, f.Name())
		if failing[f.Name()] {
			return errors.New("EIO")
		}
		return nil
	}

	refs := []event.BlobRef{"002.response.json", "001.response.sse"}
	failing[filepath.Join(dir, "001.response.sse")] = true
	errs := files.Sync(refs)
	want := []string{filepath.Join(dir, "002.response.json"), filepath.Join(dir, "001.response.sse"), dir}
	if !slices.Equal(synced, want) {
		t.Errorf("synced %v, want %v", synced, want)
	}
	if errs[0] != nil || errs[1] == nil {
		t.Errorf("errs = %v, want only the failing file's", errs)
	}

	failing = map[string]bool{dir: true}
	files.Sync(refs[:1])
	delete(failing, dir)
	if errs := files.Sync(refs[:1]); errs[0] == nil {
		t.Error("a directory that failed once was vouched for later")
	}
	if errs := files.Sync([]event.BlobRef{"003.response.json"}); errs[0] == nil {
		t.Error("a missing file was vouched for")
	}
}

// Calls that queue up behind an fsync share the next one: the newest of each thread
// is synced first, which leaves nothing to do for the older ones.
func TestQueuedCallsShareAnFsync(t *testing.T) {
	r := newTestRecorder(t)
	var refs []event.BlobRef
	inFsync, release := make(chan struct{}), make(chan struct{})
	first := true
	useRealLog(t, r, func(ref event.BlobRef) error {
		refs = append(refs, ref)
		if first {
			first = false
			close(inFsync)
			<-release
		}
		return r.requests.Sync(ref)
	})

	body := []byte(`{"model":"m"}`)
	r.Begin("POST", "/v1/messages", http.Header{}, body)
	<-inFsync
	var newest event.BlobRef
	for range 3 {
		newest = r.Begin("POST", "/v1/messages", http.Header{}, body).requestRef()
	}
	close(release)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if len(refs) != 4 || refs[1] != newest {
		t.Errorf("synced %v, want the newest of the batch first", refs)
	}
	if got := len(latestCalls(t, readItems(t, r))); got != 4 {
		t.Errorf("log has %d calls", got)
	}
}

// An fsync stuck on a dead disk costs the proxy nothing, as a stuck log doesn't.
func TestStuckFsyncDoesNotBlockTheHotPath(t *testing.T) {
	r := newTestRecorder(t)
	release := make(chan struct{})
	useRealLog(t, r, func(event.BlobRef) error {
		<-release
		return nil
	})

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range callQueue * 4 {
			r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"model":"m"}`))
		}
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Begin blocked on a stuck fsync")
	}
	close(release)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}

// Only what an item refers to is worth waiting for.
func TestOnlyItemsWaitForAnFsync(t *testing.T) {
	r := newTestRecorder(t)
	var synced atomic.Int64
	useRealLog(t, r, func(event.BlobRef) error {
		synced.Add(1)
		return nil
	})
	r.Begin("POST", "/v1/messages/count_tokens", http.Header{}, []byte(`{"messages":[]}`))
	r.Begin("POST", "/v1/messages", http.Header{}, nil)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if got := synced.Load(); got != 0 {
		t.Errorf("%d fsyncs", got)
	}
}

// Losing the log must not lose the recording.
func TestRecordingSurvivesNoSessionLog(t *testing.T) {
	// An ID the session log refuses, in a name the filesystem accepts.
	r, err := New(filepath.Join(t.TempDir(), "sessions"), `odd\agent`, "test")
	if err != nil {
		t.Fatal(err)
	}
	if r.calls != nil {
		t.Fatal("expected no session log")
	}
	body := []byte(`{"model":"m"}`)
	ex := r.Begin("POST", "/v1/messages", http.Header{}, body)
	writeAndClose(t, ex.ResponseWriter(200, http.Header{}), `{}`)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	ref := eventFor(t, r.Dir(), "request", 1).BodyRef
	if got, err := sessionlog.NewRequestReader(r.Dir()).Get(ref); err != nil || !bytes.Equal(got, body) {
		t.Errorf("Get(%q) = %q, %v", ref, got, err)
	}
}

func TestRecordingIsASessionInTheStore(t *testing.T) {
	r := newTestRecorder(t)
	r.Close()
	got, err := sessionlog.NewStore(filepath.Dir(r.Dir())).List(context.Background(), event.SessionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || string(got[0].ID) != filepath.Base(r.Dir()) || got[0].Kind != "wrapped:claude" {
		t.Errorf("List = %+v", got)
	}
}

// syntheticRequest is a Claude Code request after n turns: the conversation first,
// then system and tools, with the cache marker moving along the last message.
func syntheticRequest(messages []byte, marker int, tools []byte) []byte {
	var b bytes.Buffer
	b.WriteString(`{"model":"claude-opus-4-6","messages":[`)
	b.Write(messages)
	fmt.Fprintf(&b, `{"role":"user","content":"turn %d","cache_control":{"type":"ephemeral"}}],"system":`, marker)
	b.Write(tools)
	b.WriteString(`,"tools":[`)
	b.Write(tools)
	b.WriteString(`],"max_tokens":64000,"stream":true}`)
	return b.Bytes()
}

func recordTurns(t *testing.T, turns int) (dir string, onDisk, verbatim int64) {
	t.Helper()
	r := newTestRecorder(t)
	turn := []byte(`{"role":"assistant","content":"` + strings.Repeat("words ", 512) + `"},`)
	tools := []byte(`"` + strings.Repeat("schema ", 4096) + `"`)
	var messages []byte
	refs := make([]event.BlobRef, 0, turns)
	bodies := make([][]byte, 0, turns)
	for i := range turns {
		messages = append(messages[:len(messages):len(messages)], turn...)
		body := syntheticRequest(messages, i, tools)
		ex := r.Begin("POST", "/v1/messages", http.Header{}, body)
		writeAndClose(t, ex.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}}), "data: {}\n\n")
		verbatim += int64(len(body))
		refs = append(refs, ex.requestRef())
		bodies = append(bodies, body)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	reader := sessionlog.NewRequestReader(r.Dir())
	for i, ref := range refs {
		got, err := reader.Get(ref)
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		if !bytes.Equal(got, bodies[i]) {
			t.Fatalf("turn %d: rebuilt body differs", i)
		}
	}

	err := filepath.WalkDir(r.Dir(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			onDisk += info.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.Dir(), onDisk, verbatim
}

// TestLongSessionStaysLinear is a 500-turn session of about 3 KB a turn on 56 KB
// of system and tools. Storing each request whole would take about 400 MB.
func TestLongSessionStaysLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("records 750 turns")
	}
	_, half, _ := recordTurns(t, 250)
	_, full, verbatim := recordTurns(t, 500)
	t.Logf("500 turns: %d bytes on disk, %d bytes of requests (%.1f%%); 250 turns: %d bytes",
		full, verbatim, 100*float64(full)/float64(verbatim), half)

	if ratio := float64(full) / float64(half); ratio > 2.5 {
		t.Errorf("doubling the turns grew the session %.2fx (%d to %d bytes), want about 2x", ratio, half, full)
	}
	if full > verbatim/20 {
		t.Errorf("session took %d bytes, more than 5%% of the %d bytes of requests", full, verbatim)
	}
}

// hostedLog counts what goes through it, as a launch process's writer would see it.
type hostedLog struct {
	sessionlog.Log
	appends atomic.Int32
	closed  atomic.Bool
}

func (h *hostedLog) Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	h.appends.Add(1)
	return h.Log.Append(ctx, epoch, item)
}

func (h *hostedLog) Close() error {
	h.closed.Store(true)
	return h.Log.Close()
}

func TestLogHostSeesEveryCallAndIsClosedBeforeTheLeaseGoes(t *testing.T) {
	var host *hostedLog
	var id event.SessionID
	r, err := New(t.TempDir(), "claude", "test", WithLogHost(func(sid event.SessionID, log sessionlog.Log, _ sessionlog.Lease) sessionlog.Log {
		id = sid
		host = &hostedLog{Log: log}
		return host
	}))
	if err != nil {
		t.Fatal(err)
	}
	if host == nil || string(id) != filepath.Base(r.Dir()) {
		t.Fatalf("host not called for %s: got %q", r.Dir(), id)
	}
	r.logCall(1, event.ModelCall{Model: "m"}, nil)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if host.appends.Load() != 1 || !host.closed.Load() {
		t.Fatalf("appends %d, closed %v", host.appends.Load(), host.closed.Load())
	}
	if got := readItems(t, r); len(got) != 1 {
		t.Fatalf("%d entries", len(got))
	}
}

func TestLogHostThatDeclinesLeavesTheLogAsItWas(t *testing.T) {
	r, err := New(t.TempDir(), "claude", "test", WithLogHost(func(event.SessionID, sessionlog.Log, sessionlog.Lease) sessionlog.Log {
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	r.logCall(1, event.ModelCall{Model: "m"}, nil)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readItems(t, r); len(got) != 1 {
		t.Fatalf("%d entries", len(got))
	}
}
