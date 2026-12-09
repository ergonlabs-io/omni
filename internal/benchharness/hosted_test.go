package benchharness

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const fakeKey = "sk-or-v1-FAKEKEY-do-not-leak-0123456789abcdef"

// upstream is a stand-in for a hosted provider. It wants the key as a Bearer token,
// and says what it saw of every request.
type upstream struct {
	script *Scripted
	// echo makes the provider answer with the key in an error, as a careless one might.
	echo bool

	mu    sync.Mutex
	auths []string
	other []string // any other credential-looking header
	paths []string
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.auths = append(u.auths, r.Header.Get("Authorization"))
	u.paths = append(u.paths, r.URL.Path)
	for _, h := range []string{"X-Api-Key", "Cookie", "Proxy-Authorization"} {
		if r.Header.Get(h) != "" {
			u.other = append(u.other, h)
		}
	}
	u.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+fakeKey {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"no key"}}`)
		return
	}
	if u.echo {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":{"message":"bad request from key %s"}}`, fakeKey)
		return
	}
	u.script.ServeHTTP(w, r)
}

func hostedCampaign(t *testing.T, up *upstream) (*Campaign, *fakeEngine, string) {
	t.Helper()
	task, base := fixture(t)
	fake := newFakeEngine(t, base)
	out := t.TempDir()
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	c := &Campaign{Engine: fake, Tasks: []*Task{task}, Images: map[string]string{task.ID: "image"},
		Harnesses: []Harness{&miniAgent{engine: fake, key: "container-side-key"}}, Model: "scripted-model",
		ModelDigest: srv.URL + "#scripted-model", ModelClass: ClassHostedFree, ModelKey: fakeKey,
		Set: SetFixture, N: 2, Out: out, Log: log.New(io.Discard, "", 0),
		Backend: func(*Task) (string, func(), error) { return srv.URL, func() {}, nil }}
	return c, fake, out
}

// leaks lists every file under dir that holds the key or a piece of it.
func leaks(t *testing.T, dirs ...string) []string {
	t.Helper()
	var found []string
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, needle := range []string{fakeKey, "FAKEKEY-do-not-leak", fakeKey[:20]} {
				if strings.Contains(string(b), needle) {
					found = append(found, p)
					break
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

func TestAHostedKeyIsAddedByTheProxyAndWrittenNowhere(t *testing.T) {
	up := &upstream{script: &Scripted{Model: "scripted-model", Steps: []Step{{Bash: `echo fixed > code.txt`}, {Text: "Done."}}}}
	c, fake, out := hostedCampaign(t, up)
	hist := filepath.Join(t.TempDir(), "history.jsonl")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	runs, err := ReadJournal(out)
	if err != nil || len(runs) != 2 {
		t.Fatalf("journal %d runs, %v", len(runs), err)
	}
	for _, r := range runs {
		if r.Status != StatusPassed {
			t.Fatalf("status %s: %s", r.Status, r.Error)
		}
	}
	// The provider got the key from the proxy, and nothing the container sent.
	up.mu.Lock()
	for i, a := range up.auths {
		if a != "Bearer "+fakeKey {
			t.Errorf("request %d reached the provider with Authorization %q", i, a)
		}
	}
	if len(up.auths) == 0 || len(up.other) > 0 {
		t.Errorf("%d requests, other credentials %v", len(up.auths), up.other)
	}
	up.mu.Unlock()

	// Everything this machine writes: the campaign directory, a history, the report.
	must(t, AppendHistory(hist, HistoryEntry{Campaign: "x", Date: time.Now().UTC(), Set: SetFixture, Purpose: PurposeDev,
		Tasks: []string{"demo"}, Harnesses: map[string]string{"mini": "1"}}))
	rep := BuildReport(ReportContext{Set: SetFixture, Model: c.Model, ModelDigest: c.ModelDigest, ModelClass: c.ModelClass, N: c.N}, runs)
	must(t, rep.Write(out))
	if got := leaks(t, out, filepath.Dir(hist), fake.dir); len(got) > 0 {
		t.Errorf("the key is in %v", got)
	}
	// And nothing the containers were made with or told.
	for _, s := range fake.specs {
		if strings.Contains(fmt.Sprintf("%+v %v", s, createArgs(s)), "FAKEKEY") {
			t.Errorf("a container spec holds the key: %+v", s)
		}
		if s.Network != NoNetwork {
			t.Errorf("container %s has network %q", s.Name, s.Network)
		}
	}
	if pins, _ := os.ReadFile(filepath.Join(out, pinsName)); !strings.Contains(string(pins), `"model_digest": "`+c.ModelDigest+`"`) || !strings.Contains(string(pins), "hosted-free") {
		t.Errorf("pins %s", pins)
	}
	if md := rep.Markdown(); !strings.Contains(md, "can change what answers to the same name") && !strings.Contains(md, "may not be the same experiment") {
		t.Errorf("the report doesn't say a hosted model can change under its name:\n%s", md)
	}
}

func TestAKeyAProviderEchoesIsScrubbedFromWhatIsWritten(t *testing.T) {
	up := &upstream{echo: true}
	c, fake, out := hostedCampaign(t, up)
	c.N = 1
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	runs, _ := ReadJournal(out)
	if len(runs) == 0 {
		t.Fatal("no runs")
	}
	if got := leaks(t, out, fake.dir); len(got) > 0 {
		t.Errorf("an echoed key is in %v", got)
	}
}

func TestASecretNeverPrintsItself(t *testing.T) {
	s := Secret(fakeKey)
	type holder struct{ K Secret }
	for _, got := range []string{
		fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s %q %x", s, holder{s}, holder{s}, s, s, s), fmt.Errorf("failed with %v: %w", s, io.EOF).Error(),
	} {
		if strings.Contains(got, "FAKEKEY") {
			t.Errorf("printed %q", got)
		}
	}
	if got := s.Scrub("a " + fakeKey + " b"); strings.Contains(got, "FAKEKEY") || !strings.Contains(got, redacted) {
		t.Errorf("scrubbed to %q", got)
	}
	if Secret("").Scrub("text") != "text" {
		t.Error("an empty secret changed text")
	}
}

func TestCheckHostedModel(t *testing.T) {
	d, err := CheckHostedModel("https://openrouter.ai/api/", "vendor/m:free")
	if err != nil || d != "https://openrouter.ai/api#vendor/m:free" {
		t.Errorf("digest %q, %v", d, err)
	}
	for _, bad := range []string{"http://openrouter.ai/api", "https://user:pass@openrouter.ai/api", "https://openrouter.ai/api?key=SECRETVALUE", "openrouter.ai", ""} {
		_, err := CheckHostedModel(bad, "m")
		if err == nil {
			t.Errorf("%q was allowed", bad)
			continue
		}
		if strings.Contains(err.Error(), "SECRETVALUE") || strings.Contains(err.Error(), "pass") {
			t.Errorf("the error repeats a credential: %v", err)
		}
	}
}

func TestAHostedFreeModelStillGetsPublicTasksOnly(t *testing.T) {
	pub := &Task{ID: "a", Visibility: VisibilityPublic}
	priv := &Task{ID: "b", Visibility: VisibilityPrivate}
	p := RunPolicy{Model: "m", Class: ClassHostedFree, Tasks: []*Task{pub}, Harnesses: []Harness{Null{}}, N: 1}
	if _, err := p.Check(nil, time.Now()); err != nil {
		t.Errorf("a public task: %v", err)
	}
	p.Tasks = []*Task{pub, priv}
	if _, err := p.Check(nil, time.Now()); err == nil {
		t.Error("a private task went to a hosted free model")
	}
}

// oneByte hands a stream out a byte at a time, so a key is split across reads.
type oneByte struct{ r io.Reader }

func (o oneByte) Read(p []byte) (int, error) { return o.r.Read(p[:min(1, len(p))]) }

func TestScrubReaderCatchesAKeySplitAcrossReadsAndDelaysNothingElse(t *testing.T) {
	in := "data: one\n\nprefix " + fakeKey + " suffix sk-or-v1-FAKE sk-or\n\ndata: " + fakeKey[:25]
	sr := &scrubReader{src: io.NopCloser(oneByte{strings.NewReader(in)}), key: []byte(fakeKey)}
	got, err := io.ReadAll(sr)
	if err != nil {
		t.Fatal(err)
	}
	want := "data: one\n\nprefix [redacted] suffix sk-or-v1-FAKE sk-or\n\ndata: " + fakeKey[:25]
	if string(got) != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	// Text that doesn't end in a piece of the key comes out at once.
	pr, pw := io.Pipe()
	sr = &scrubReader{src: pr, key: []byte(fakeKey)}
	go func() { _, _ = pw.Write([]byte("data: hi\n\n")) }()
	buf := make([]byte, 64)
	n, err := sr.Read(buf)
	if err != nil || string(buf[:n]) != "data: hi\n\n" {
		t.Errorf("read %q, %v", buf[:n], err)
	}
	pw.Close()
}

func TestTheKeyedHopSetsTheKeyAndDropsEverythingElse(t *testing.T) {
	var got http.Header
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, path = r.Header.Clone(), r.URL.RequestURI()
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, "slow down "+fakeKey)
	}))
	defer srv.Close()
	target := mustURL(t, srv.URL+"/api")
	hop := httptest.NewServer(newKeyedForward(target, fakeKey, "", nil))
	defer hop.Close()
	req, _ := http.NewRequest(http.MethodPost, hop.URL+"/v1/chat/completions?api_key=zzz", strings.NewReader("{}"))
	for k, v := range map[string]string{"Authorization": "Bearer from-container", "X-Api-Key": "from-container", "Cookie": "c=1"} {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if got.Get("Authorization") != "Bearer "+fakeKey || got.Get("X-Api-Key") != "" || got.Get("Cookie") != "" {
		t.Errorf("provider saw %v", got)
	}
	if path != "/api/v1/chat/completions" {
		t.Errorf("provider path %q", path)
	}
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "7" {
		t.Errorf("status %d, Retry-After %q: a rate limit has to arrive as one", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if strings.Contains(string(body), "FAKEKEY") {
		t.Errorf("body %q", body)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	must(t, err)
	return u
}

const publicTasksDir = "repotasks-public"

func loadPublicTasks(t *testing.T) []*Task {
	t.Helper()
	entries, err := os.ReadDir(publicTasksDir)
	must(t, err)
	var tasks []*Task
	for _, e := range entries {
		if e.IsDir() {
			task, err := LoadTask(filepath.Join(publicTasksDir, e.Name()))
			must(t, err)
			tasks = append(tasks, task)
		}
	}
	if len(tasks) != 21 {
		t.Fatalf("%d public tasks, want 21 (15 base, 6 hard)", len(tasks))
	}
	return tasks
}

func TestPublicTasksFollowTheFormatAndAreMarkedPublic(t *testing.T) {
	for _, task := range loadPublicTasks(t) {
		for _, p := range CheckRepoTask(task) {
			t.Errorf("%s", p)
		}
		if task.Visibility != VisibilityPublic || task.Split != SplitDev {
			t.Errorf("%s is %s/%s, want public/dev", task.ID, task.Visibility, task.Split)
		}
		if !strings.Contains(task.Source, "evals/harness-compare") || !strings.Contains(task.Source, "made-up") {
			t.Errorf("%s: source %q should name evals/harness-compare and say the code is made up", task.ID, task.Source)
		}
	}
}

func TestPublicTasksValidateWithoutContainers(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 isn't on PATH")
	}
	for _, task := range loadPublicTasks(t) {
		t.Run(task.ID, func(t *testing.T) {
			if r := ValidateLocal(t.Context(), task, "../.."); !r.OK() {
				t.Fatalf("null=%g oracle=%g: %v", r.Null, r.Oracle, r.Err)
			}
		})
	}
}

func TestPrivateTasksStayPrivate(t *testing.T) {
	for _, task := range loadRepoTasks(t) {
		if task.Visibility != VisibilityPrivate {
			t.Errorf("%s is %s: its code is private omni code", task.ID, task.Visibility)
		}
	}
}

func TestKeyedForwardPinsTheUpstream(t *testing.T) {
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()
	target, err := url.Parse(srv.URL)
	must(t, err)
	hop := httptest.NewServer(newKeyedForward(target, fakeKey, "deepinfra/fp8", nil))
	defer hop.Close()

	// A harness's own routing is replaced, and the rest of the body is untouched.
	resp, err := http.Post(hop.URL+"/v1/messages", "application/json",
		strings.NewReader(`{"model":"m","provider":{"order":["dear"]},"max_tokens":5}`))
	must(t, err)
	must(t, resp.Body.Close())
	want := `{"max_tokens":5,"model":"m","provider":{"allow_fallbacks":false,"order":["deepinfra/fp8"]}}`
	if string(got) != want {
		t.Errorf("sent %s, want %s", got, want)
	}

	got = nil
	resp, err = http.Post(hop.URL+"/v1/messages", "application/json", strings.NewReader(`not json`))
	must(t, err)
	must(t, resp.Body.Close())
	if resp.StatusCode != http.StatusBadRequest || got != nil {
		t.Errorf("an unpinnable request went out: %d %s", resp.StatusCode, got)
	}
}
