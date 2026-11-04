package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/tools"
)

var uploadSeq sync.Map

// upload sends a file the way a client does, a chunk at a time.
func upload(t *testing.T, c *Client, name string, data []byte) event.Artifact {
	t.Helper()
	key, _ := uploadSeq.LoadOrStore(t.Name()+name, fmt.Sprintf("up-%s-%d", name, len(data)))
	begun := rpc[ArtifactBeginResult](t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: key.(string), Name: name, Size: int64(len(data))})
	for offset := begun.Next; offset < int64(len(data)); {
		end := min(offset+int64(begun.MaxChunkBytes), int64(len(data)))
		wrote := rpc[ArtifactWriteResult](t, c, "artifact.write", ArtifactWriteParams{ID: begun.ID, Offset: offset, Data: data[offset:end]})
		offset = wrote.Next
	}
	sum := sha256.Sum256(data)
	return rpc[ArtifactFinishResult](t, c, "artifact.finish", ArtifactFinishParams{ID: begun.ID, SHA256: hex.EncodeToString(sum[:])}).Artifact
}

func reference(ids ...event.ArtifactID) []event.Part {
	parts := make([]event.Part, len(ids))
	for i, id := range ids {
		parts[i] = event.Part{Type: event.PartArtifact, Artifact: &event.Artifact{ID: id}}
	}
	return parts
}

func logged(t *testing.T, h *harness, id event.SessionID) []event.Entry {
	t.Helper()
	entries, err := h.store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func userMessages(entries []event.Entry) []event.UserMessage {
	var out []event.UserMessage
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.UserMessage); ok {
			out = append(out, m)
		}
	}
	return out
}

func filesOf(m event.UserMessage) []event.Part {
	var out []event.Part
	for _, p := range m.Content {
		if p.Artifact != nil {
			out = append(out, p)
		}
	}
	return out
}

func logBytes(t *testing.T, h *harness, id event.SessionID) []byte {
	t.Helper()
	var all bytes.Buffer
	dir := filepath.Join(h.home, "sessions", string(id))
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		// The copy itself is the one place the contents belong.
		if rel, _ := filepath.Rel(dir, path); strings.HasPrefix(rel, "attachments") {
			return nil
		}
		data, err := os.ReadFile(path)
		all.Write(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all.Bytes()
}

// A file bigger than any frame goes in whole, and what the log gets is a note and
// the daemon's facts about it, with the session marked before the message.
func TestAttachingAFileBiggerThanAFrame(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	canary := "CANARY-CONTENTS-do-not-log"
	body := []byte(canary + "\n" + strings.Repeat("0123456789abcde\n", (maxFrame+1<<20)/16))
	limits := artifacts.DefaultLimits()
	if int64(len(body)) > limits.MaxFileBytes {
		t.Fatalf("a %d byte file is over the limit", len(body))
	}
	a := upload(t, c, "big.log", body)

	r := rpc[SubmitResult](t, c, "session.submit", SubmitParams{
		SessionID: s.ID, ClientMsgID: "m1",
		Input: Input{Content: append([]event.Part{{Type: event.PartText, Text: "what is in this?"}}, reference(a.ID)...)},
	})

	entries := logged(t, h, s.ID)
	var taintSeq, messageSeq uint64
	for _, e := range entries {
		switch e.Item.Body.(type) {
		case event.Taint:
			taintSeq = e.Seq
		case event.UserMessage:
			messageSeq = e.Seq
		}
	}
	if taintSeq == 0 || taintSeq >= messageSeq || messageSeq != r.Seq {
		t.Fatalf("taint at %d, message at %d, submit said %d", taintSeq, messageSeq, r.Seq)
	}
	m := userMessages(entries)[0]
	if len(m.Content) != 2 || m.Content[0].Text != "what is in this?" {
		t.Fatalf("content = %+v", m.Content)
	}
	part := m.Content[1]
	if part.Type != event.PartText || part.Artifact == nil || part.Artifact.Session != s.ID || part.Artifact.Name != "big.log" {
		t.Fatalf("part = %+v", part)
	}
	path := filepath.Join(h.home, "sessions", string(s.ID), "attachments", string(a.ID), "big.log")
	if !strings.Contains(part.Text, path) {
		t.Errorf("note %q doesn't say %s", part.Text, path)
	}
	copied, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(copied, body) {
		t.Fatalf("copy: %d bytes, %v", len(copied), err)
	}
	if bytes.Contains(logBytes(t, h, s.ID), []byte(canary)) {
		t.Error("the file's contents reached the session's log")
	}

	got := rpc[SessionResult](t, c, "session.get", SessionRef{s.ID}).Session
	if !got.Tainted {
		t.Error("session isn't tainted")
	}
	if marks := taints(logged(t, h, s.ID)); len(marks) != 1 || marks[0].By != event.TaintFile {
		t.Errorf("an attachment is logged as %+v", marks)
	}
	if got.Title.Text != "what is in this?" {
		t.Errorf("title = %q", got.Title.Text)
	}
}

func TestARetryOfASendChangesNothing(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	a := upload(t, c, "a.txt", []byte("hello"))
	params := SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: reference(a.ID)}}
	first := rpc[SubmitResult](t, c, "session.submit", params)
	again := rpc[SubmitResult](t, c, "session.submit", params)
	if first.Seq != again.Seq {
		t.Errorf("seqs %d and %d", first.Seq, again.Seq)
	}
	entries := logged(t, h, s.ID)
	if n := len(userMessages(entries)); n != 1 {
		t.Errorf("%d messages", n)
	}
	taints := 0
	for _, e := range entries {
		if _, ok := e.Item.Body.(event.Taint); ok {
			taints++
		}
	}
	if taints != 1 {
		t.Errorf("%d taints", taints)
	}
}

func TestANewSessionCanStartWithAFile(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	a := upload(t, c, "report notes.md", []byte("# hi"))
	s := rpc[SessionResult](t, c, "session.create", CreateSessionParams{
		ClientMsgID: "c", Path: filepath.Join(h.home, "proj"), Input: &Input{Content: reference(a.ID)},
	}).Session
	if !s.Tainted {
		t.Error("session isn't tainted")
	}
	if s.Title.Source != TitlePrompt || s.Title.Text != "report notes.md" {
		t.Errorf("title = %+v", s.Title)
	}
	part := userMessages(logged(t, h, s.ID))[0].Content[0]
	if part.Artifact == nil || !strings.HasSuffix(strings.SplitN(part.Text, " (", 2)[0], "report_notes.md") {
		t.Errorf("part = %+v", part)
	}
}

// What a hostile client can write in a part is an upload's ID. Everything else is the
// daemon's to say, because a sandbox opens what the log says.
func TestInputCantForgeAnAttachment(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	a := upload(t, c, "a.txt", []byte("hello"))
	other := event.Artifact{ID: "art_00000000000000000000000000000000", Session: "ses_other", Name: "x"}
	for name, parts := range map[string][]event.Part{
		"text claiming a file": {{Type: event.PartText, Text: "hi", Artifact: &other}},
		"reference with facts": {{Type: event.PartArtifact, Artifact: &event.Artifact{ID: a.ID, Session: "ses_other"}}},
		"reference with name":  {{Type: event.PartArtifact, Artifact: &event.Artifact{ID: a.ID, Name: "x"}}},
		"reference with text":  {{Type: event.PartArtifact, Text: "hi", Artifact: &event.Artifact{ID: a.ID}}},
		"no artifact":          {{Type: event.PartArtifact}},
		"no id":                {{Type: event.PartArtifact, Artifact: &event.Artifact{}}},
		"twice":                reference(a.ID, a.ID),
	} {
		t.Run(name, func(t *testing.T) {
			refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: name, Input: Input{Content: parts}}, CodeInvalidParams)
		})
	}
	if n := len(userMessages(logged(t, h, s.ID))); n != 0 {
		t.Errorf("%d messages got in", n)
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{s.ID}).Session; got.Tainted {
		t.Error("a refused message tainted the session")
	}
}

func TestAnUnknownUploadChangesNothing(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	stranger := h.client("b")
	a := upload(t, c, "a.txt", []byte("hello"))
	for name, id := range map[string]event.ArtifactID{"made up": "art_00000000000000000000000000000000", "path": "../../../etc/passwd"} {
		refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: name, Input: Input{Content: reference(id)}}, CodeNotFound)
	}
	theirs := SubmitParams{SessionID: s.ID, ClientMsgID: "theirs", Input: Input{Content: reference(a.ID)}}
	refused(t, stranger, "session.submit", theirs, CodeNotFound)
	refused(t, stranger, "artifact.write", ArtifactWriteParams{ID: a.ID, Data: []byte("x")}, CodeNotFound)
	refused(t, stranger, "artifact.discard", ArtifactRef{a.ID}, CodeNotFound)
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{s.ID}).Session; got.Tainted {
		t.Error("a refused file tainted the session")
	}
	if _, err := os.Stat(filepath.Join(h.home, "sessions", string(s.ID), "attachments")); err == nil {
		t.Error("a refused file reached the session")
	}
}

// One session's file isn't another's to refer to.
func TestAFileStaysInTheSessionItWentTo(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	first, second := h.session(c, "s1"), h.session(c, "s2")
	a := upload(t, c, "a.txt", []byte("hello"))
	rpc[SubmitResult](t, c, "session.submit", SubmitParams{SessionID: first.ID, ClientMsgID: "m", Input: Input{Content: reference(a.ID)}})
	refused(t, c, "session.submit", SubmitParams{SessionID: second.ID, ClientMsgID: "m2", Input: Input{Content: reference(a.ID)}}, CodeNotFound)
}

func TestLimitsHoldOverTheWire(t *testing.T) {
	h := newHarness(t)
	l := artifacts.DefaultLimits()
	l.MaxFileBytes, l.MaxChunkBytes, l.MaxPerMessage = 32, 8, 2
	h.fileLimits = &l
	h.restart()
	c := h.client("a")
	s := h.session(c, "s")

	e := refused(t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: "big", Name: "a.txt", Size: 33}, CodeAttachmentRefused)
	if e.Data.ReasonCode != artifacts.ReasonTooLarge {
		t.Errorf("reason = %q", e.Data.ReasonCode)
	}
	refused(t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: "neg", Name: "a.txt", Size: -1}, CodeInvalidParams)
	refused(t, c, "artifact.begin", ArtifactBeginParams{Name: "a.txt", Size: 1}, CodeInvalidParams)

	begun := rpc[ArtifactBeginResult](t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: "k", Name: "a.txt", Size: 16})
	if begun.MaxChunkBytes != 8 {
		t.Errorf("chunk = %d", begun.MaxChunkBytes)
	}
	refused(t, c, "artifact.write", ArtifactWriteParams{ID: begun.ID, Data: make([]byte, 9)}, CodeInvalidParams)
	refused(t, c, "artifact.write", map[string]any{"id": begun.ID, "offset": 0, "data": "not base64!"}, CodeInvalidParams)

	a, b, d := upload(t, c, "a2.txt", []byte("1")), upload(t, c, "b.txt", []byte("2")), upload(t, c, "d.txt", []byte("3"))
	e = refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: reference(a.ID, b.ID, d.ID)}}, CodeAttachmentRefused)
	if e.Data.ReasonCode != artifacts.ReasonTooMany {
		t.Errorf("reason = %q", e.Data.ReasonCode)
	}
}

func TestTheDaemonSaysWhatAFileCanDo(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	limits := rpc[ArtifactCheckResult](t, c, "artifact.check", ArtifactCheckParams{})
	if limits.Limits != artifacts.DefaultLimits() || limits.Verdict != nil {
		t.Errorf("limits = %+v", limits)
	}
	verdict := func(p ArtifactCheckParams) artifacts.Verdict {
		t.Helper()
		v := rpc[ArtifactCheckResult](t, c, "artifact.check", p).Verdict
		if v == nil {
			t.Fatal("no verdict")
		}
		return *v
	}
	if v := verdict(ArtifactCheckParams{Name: "main.go", Size: 10, Model: "any"}); !v.Usable || v.Kind != artifacts.KindText {
		t.Errorf("code: %+v", v)
	}
	if v := verdict(ArtifactCheckParams{Name: "a.png", Size: 10}); v.Usable || v.ReasonCode != artifacts.ReasonImage || v.Problem == "" {
		t.Errorf("image: %+v", v)
	}
	h.wrap("ses_w")
	if v := verdict(ArtifactCheckParams{Name: "main.go", Size: 10, SessionID: "ses_w"}); v.Usable || v.ReasonCode != artifacts.ReasonAgent {
		t.Errorf("wrapped: %+v", v)
	}
	refused(t, c, "artifact.check", ArtifactCheckParams{Name: "a.txt", SessionID: "ses_nope"}, CodeNotFound)
}

// A refused type never gets as far as a session, whichever name it came in under.
func TestARefusedFileIsSaidToBeBeforeItIsSent(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	e := refused(t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: "img", Name: "a.png", Size: 4}, CodeAttachmentRefused)
	if e.Data.ReasonCode != artifacts.ReasonImage || e.Message == "" {
		t.Errorf("begin: %+v", e)
	}
	header := []byte("\x89PNG\r\n\x1a\n")
	begun := rpc[ArtifactBeginResult](t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: "k", Name: "a.txt", Size: int64(len(header))})
	rpc[ArtifactWriteResult](t, c, "artifact.write", ArtifactWriteParams{ID: begun.ID, Data: header})
	e = refused(t, c, "artifact.finish", ArtifactFinishParams{ID: begun.ID}, CodeAttachmentRefused)
	if e.Data.ReasonCode != artifacts.ReasonImage {
		t.Errorf("finish: %+v", e)
	}
}

func TestAnObserverCantUpload(t *testing.T) {
	h := newHarness(t)
	h.tune = func(s *Server) {
		s.grantsFor = func(ClientInfo) []string { return []string{grantObserve} }
	}
	h.restart()
	c := h.client("a")
	rpc[ArtifactCheckResult](t, c, "artifact.check", ArtifactCheckParams{})
	refused(t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: "k", Name: "a.txt", Size: 1}, CodeNotPermitted)
	refused(t, c, "artifact.write", ArtifactWriteParams{ID: "art_x", Data: []byte("x")}, CodeNotPermitted)
	refused(t, c, "artifact.finish", ArtifactFinishParams{ID: "art_x"}, CodeNotPermitted)
	refused(t, c, "artifact.discard", ArtifactRef{"art_x"}, CodeNotPermitted)
}

func TestAWrappedSessionRefusesAFile(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	h.wrap("ses_w")
	a := upload(t, c, "a.txt", []byte("hello"))
	refused(t, c, "session.submit", SubmitParams{SessionID: "ses_w", ClientMsgID: "m", Input: Input{Content: reference(a.ID)}}, CodeNotNative)
}

func TestAnEndedSessionKeepsTheFileUntilItResumes(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: "x"})
	a := upload(t, c, "a.txt", []byte("hello"))
	params := SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: reference(a.ID)}}
	refused(t, c, "session.submit", params, CodeSessionBusy)
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{s.ID}).Session; got.Tainted {
		t.Error("an ended session took the taint without the file")
	}
	rpc[SessionResult](t, c, "session.resume", ResumeParams{SessionID: s.ID, ClientMsgID: "r"})
	params.ClientMsgID = "m2"
	rpc[SubmitResult](t, c, "session.submit", params)
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{s.ID}).Session; !got.Tainted {
		t.Error("not tainted")
	}
}

// A fork copies the log, so it says what the source said, and it is tainted too.
func TestAForkKeepsTheSourcesFile(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	a := upload(t, c, "a.txt", []byte("hello"))
	rpc[SubmitResult](t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: reference(a.ID)}})
	fork := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f"}).Session
	if !fork.Tainted {
		t.Error("fork isn't tainted")
	}
	part := userMessages(logged(t, h, fork.ID))[0].Content[0]
	if part.Artifact == nil || part.Artifact.Session != s.ID {
		t.Errorf("part = %+v", part)
	}
}

func TestDiscardingLetsAComposerTakeAFileBack(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	a := upload(t, c, "a.txt", []byte("hello"))
	rpc[Empty](t, c, "artifact.discard", ArtifactRef{a.ID})
	refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: reference(a.ID)}}, CodeNotFound)
}

func TestWithoutAStoreAFileIsRefused(t *testing.T) {
	h := newHarness(t)
	h.tune = func(s *Server) { s.cfg.Artifacts = nil }
	h.restart()
	c := h.client("a")
	s := h.session(c, "s")
	refused(t, c, "artifact.check", ArtifactCheckParams{}, CodeAttachmentRefused)
	refused(t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: "k", Name: "a.txt", Size: 1}, CodeAttachmentRefused)
	refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: reference("art_x")}}, CodeAttachmentRefused)
}

// A daemon restart loses what wasn't sent, and says so as an unknown file.
func TestARestartLosesWhatWasNotSent(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "s")
	a := upload(t, c, "a.txt", []byte("hello"))
	h.restart()
	c = h.client("a")
	refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: reference(a.ID)}}, CodeNotFound)
}

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The whole way: a picture goes up, reaches the session's log by digest, and the
// bytes are kept where a request can find them.
func TestAnAttachedImageIsKeptForTheModel(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	data := tinyPNG(t)
	begun := rpc[ArtifactBeginResult](t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: "k", Name: "shot.png", Size: int64(len(data)), Model: "claude-opus-5-5"})
	rpc[ArtifactWriteResult](t, c, "artifact.write", ArtifactWriteParams{ID: begun.ID, Data: data})
	a := rpc[ArtifactFinishResult](t, c, "artifact.finish", ArtifactFinishParams{ID: begun.ID}).Artifact
	s := rpc[SessionResult](t, c, "session.create", CreateSessionParams{
		ClientMsgID: "c", Path: filepath.Join(h.home, "proj"), Model: "claude-opus-5-5", Input: &Input{Content: reference(a.ID)},
	}).Session
	part := userMessages(logged(t, h, s.ID))[0].Content[0]
	if part.Image == nil || part.Image.MediaType != "image/png" || part.Image.Session != s.ID || part.Artifact == nil {
		t.Fatalf("part = %+v", part)
	}
	got, ok := tools.LoadImage(filepath.Join(h.home, "sessions"), *part.Image)
	if !ok || !bytes.Equal(got, data) {
		t.Fatal("the bytes aren't where a request looks")
	}
	if bytes.Contains(logBytes(t, h, s.ID), []byte(base64.StdEncoding.EncodeToString(data))) {
		t.Error("the picture is on the log")
	}
	if !s.Tainted {
		t.Error("an attached image didn't taint the session")
	}
}

func TestABrokenImageIsRefusedWhenItArrives(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	data := tinyPNG(t)
	data = data[:len(data)-8]
	begun := rpc[ArtifactBeginResult](t, c, "artifact.begin", ArtifactBeginParams{ClientMsgID: "k", Name: "shot.png", Size: int64(len(data)), Model: "claude-opus-5-5"})
	rpc[ArtifactWriteResult](t, c, "artifact.write", ArtifactWriteParams{ID: begun.ID, Data: data})
	e := refused(t, c, "artifact.finish", ArtifactFinishParams{ID: begun.ID}, CodeAttachmentRefused)
	if e.Data.ReasonCode != artifacts.ReasonImage || e.Message == "" {
		t.Errorf("%+v", e)
	}
}

// A session keeps the version it started at, and an old one can't send a picture.
func TestAnOldSessionRefusesAnImage(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := rpc[SessionResult](t, c, "session.create", CreateSessionParams{ClientMsgID: "c", Path: filepath.Join(h.home, "proj"), Model: "claude-opus-5-5"}).Session
	check := func() artifacts.Verdict {
		return *rpc[ArtifactCheckResult](t, c, "artifact.check", ArtifactCheckParams{Name: "a.png", Size: 10, SessionID: s.ID}).Verdict
	}
	if v := check(); !v.Usable {
		t.Fatalf("a new session: %+v", v)
	}
	h.seed(s.ID, event.ContextPrefix{Model: "claude-opus-5-5", Family: provider.FamilyAnthropic, ProjectionVersion: 3})
	if v := check(); v.Usable || v.ReasonCode != artifacts.ReasonImage {
		t.Errorf("an old session: %+v", v)
	}
}

func TestAPDFStaysRefusedForEveryModel(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	v := rpc[ArtifactCheckResult](t, c, "artifact.check", ArtifactCheckParams{Name: "a.pdf", Size: 10, Model: "claude-opus-5-5"}).Verdict
	if v == nil || v.Usable || v.ReasonCode != artifacts.ReasonPDF {
		t.Errorf("%+v", v)
	}
}

// No model named means the daemon's default, which is what will answer.
func TestAnImageIsCheckedAgainstTheDefaultModel(t *testing.T) {
	h := newHarness(t)
	h.status = func() StatusResult { return StatusResult{Model: ModelStatus{Default: "claude-opus-5-5"}} }
	h.restart()
	c := h.client("a")
	v := rpc[ArtifactCheckResult](t, c, "artifact.check", ArtifactCheckParams{Name: "a.png", Size: 10}).Verdict
	if v == nil || !v.Usable {
		t.Errorf("%+v", v)
	}
}

func TestOfficeAttachmentIsAnnouncedAsAFile(t *testing.T) {
	h := newHarness(t)
	c := h.client("office")
	session := h.session(c, "office")
	var body bytes.Buffer
	z := zip.NewWriter(&body)
	for _, name := range []string{"[Content_Types].xml", "word/document.xml", "word/vbaProject.bin"} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("FAKE-OFFICE-CONTENTS")); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	a := upload(t, c, "fake.docx", body.Bytes())
	if !a.HasMacros {
		t.Fatal("API lost macro metadata")
	}
	rpc[SubmitResult](t, c, "session.submit", SubmitParams{SessionID: session.ID, ClientMsgID: "office-message", Input: Input{Content: reference(a.ID)}})
	messages := userMessages(logged(t, h, session.ID))
	part := messages[0].Content[0]
	path := filepath.Join(h.home, "sessions", string(session.ID), "attachments", string(a.ID), "fake.docx")
	if part.Artifact == nil || !part.Artifact.HasMacros || part.Image != nil || !strings.Contains(part.Text, path) {
		t.Fatalf("file announcement: %+v", part)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, body.Bytes()) {
		t.Fatalf("file copy: %v", err)
	}
	if bytes.Contains(logBytes(t, h, session.ID), []byte("FAKE-OFFICE-CONTENTS")) {
		t.Fatal("Office contents were inlined")
	}
}
