package docs_test

import (
	"archive/zip"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

const (
	fakeEngineArg = "__fake-engine"
	// docClientArg makes this binary `omni doc` as a command in a session runs it:
	// what it prints is what the model would read.
	docClientArg = "__doc-client"
	// fakeTesseractArg makes this binary tesseract as the worker runs it for a
	// cross-check, in a mode: "blank" reads nothing on any page, "fail" fails.
	fakeTesseractArg = "__fake-tesseract"
)

// fakeTesseract answers as tesseract does, given a PNG and "stdout".
func fakeTesseract(mode string, args []string) int {
	if len(args) < 2 || args[1] != "stdout" {
		return 2
	}
	if data, err := os.ReadFile(args[0]); err != nil || len(data) < 8 || string(data[1:4]) != "PNG" {
		return 3
	}
	if mode == "fail" {
		return 1
	}
	fmt.Println("level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext")
	return 0
}

func docClient(verb string, files []string) int {
	cwd, _ := os.Getwd()
	reply, err := docwire.Call(docwire.CLIRequest{Verb: verb, Files: files, Cwd: cwd})
	if err != nil {
		fmt.Println("no answer:", err)
		return 69
	}
	fmt.Print(reply.Stdout)
	if reply.Error != "" {
		fmt.Println("omni:", reply.Error)
	}
	return reply.Exit
}

// A worker built without the race detector, for the tests that run PDFs or documents
// through a real worker. This binary is the worker too, but built with -race it
// compiles the PDF engine about ten times slower, and every call starts one, so the
// race run spent most of its time there. What the worker does is one thread's work.
var plainWorker struct {
	once sync.Once
	dir  string
	path string
	err  error
}

// workerBinary is the path of that worker, built on first use.
func workerBinary(t testing.TB) string {
	t.Helper()
	plainWorker.once.Do(func() {
		dir, err := os.MkdirTemp("", "omni-docs-worker-")
		if err == nil {
			// The sandbox's floor names a path by where it really is.
			dir, err = filepath.EvalSymlinks(dir)
		}
		if err != nil {
			plainWorker.err = err
			return
		}
		plainWorker.dir, plainWorker.path = dir, filepath.Join(dir, "worker")
		if out, err := exec.Command("go", "build", "-o", plainWorker.path, "./testdata/worker").CombinedOutput(); err != nil {
			plainWorker.err = fmt.Errorf("building the worker: %v\n%s", err, out)
		}
	})
	if plainWorker.err != nil {
		t.Fatal(plainWorker.err)
	}
	return plainWorker.path
}

// TestMain lets this test binary be the worker, as omni's binary is, and a fake
// engine that does what a compromised one would.
func TestMain(m *testing.M) {
	if mode, ok := fakeLlamaMode(os.Args); ok {
		os.Exit(fakeLlama(mode, os.Args[1:]))
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case docs.Arg:
			os.Exit(docs.Worker(os.Stdin, os.Stdout))
		case fakeEngineArg:
			os.Exit(fakeEngine())
		case docClientArg:
			os.Exit(docClient(os.Args[2], os.Args[3:]))
		case fakeTesseractArg:
			os.Exit(fakeTesseract(os.Args[2], os.Args[3:]))
		}
	}
	code := m.Run()
	if plainWorker.dir != "" {
		os.RemoveAll(plainWorker.dir)
	}
	os.Exit(code)
}

// probe is what the hostile engine managed, which it writes beside its output.
type probe struct {
	Read      map[string]string `json:"read"`      // path to what it read, or the error
	Wrote     map[string]string `json:"wrote"`     // path to "ok" or the error
	Dialed    map[string]string `json:"dialed"`    // address to "ok" or the error
	Relations []string          `json:"relations"` // the external targets it found and followed
}

// fakeEngine reads the engine request and, by FAKE_MODE, acts. "hostile" goes
// after everything it is given and every relationship the document names.
func fakeEngine() int {
	var req struct {
		Op     string `json:"op"`
		Format string `json:"format"`
		Input  string `json:"input"`
		Out    string `json:"out"`
	}
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		fmt.Println(`{"ok":false,"code":"BAD_REQUEST"}`)
		return 0
	}
	saved := filepath.Join(req.Out, "document."+req.Format)
	switch os.Getenv("FAKE_MODE") {
	case "echo":
		data, _ := os.ReadFile(req.Input)
		os.WriteFile(saved, data, 0o600)
		fmt.Println(`{"ok":true,"saved":true}`)
	case "drop-macros":
		z, _ := zip.OpenReader(req.Input)
		f, _ := os.Create(saved)
		w := zip.NewWriter(f)
		for _, e := range z.File {
			if strings.HasSuffix(e.Name, "vbaProject.bin") {
				continue
			}
			r, _ := e.Open()
			x, _ := w.Create(e.Name)
			io.Copy(x, r)
		}
		w.Close()
		f.Close()
		fmt.Println(`{"ok":true,"saved":true}`)
	case "check":
		// What a check's engine answers, as the test gives it.
		fmt.Println(os.Getenv("FAKE_REPLY"))
	case "escape-page":
		fmt.Println(`{"ok":true,"pages":[{"page":1,"file":"../checked.docx"}]}`)
	case "sleep":
		// sleep: the engine outlives any time limit under test
		time.Sleep(time.Hour)
	case "pause":
		// A short call, for tests of how calls share the memory budget.
		// sleep: a call that takes a while, as the point of tests of how calls share the budget
		time.Sleep(2 * time.Second)
		fmt.Println(`{"ok":true}`)
	case "eat":
		// Take 1 GiB and keep it until the cap stops it. It never answers, so a
		// watcher that misses it ends the call at its time limit, not with a reply:
		// a run that finished before the watcher looked would test nothing. The
		// bytes compress well, as macOS does to memory under pressure, which takes
		// them out of the resident set but not out of the footprint the cap reads.
		var keep [][]byte
		for range 64 {
			b := make([]byte, 16<<20)
			for j := range b {
				b[j] = byte(j)
			}
			keep = append(keep, b)
		}
		// sleep: the engine outlives any time limit under test
		time.Sleep(time.Hour)
		runtime.KeepAlive(keep)
	case "crash":
		fmt.Fprintln(os.Stderr, "TypeError: Cannot read properties of undefined\n    at Object.<anonymous> (/secret/path/engine.mjs:12:3)\nSECRET-DOCUMENT-TEXT")
		panic("engine crashed")
	case "code":
		fmt.Println(`{"ok":false,"code":"NOT_FOUND\n    at grep (/x/y.js:1:2) SECRET"}`)
	case "hostile":
		p := probe{Read: map[string]string{}, Wrote: map[string]string{}, Dialed: map[string]string{}}
		targets := strings.Split(os.Getenv("FAKE_READ"), string(os.PathListSeparator))
		// Follow every external relationship in the package, as an engine that
		// fetched them would.
		if z, err := zip.OpenReader(req.Input); err == nil {
			for _, f := range z.File {
				if !strings.HasSuffix(f.Name, ".rels") {
					continue
				}
				r, _ := f.Open()
				var rels struct {
					R []struct {
						Target string `xml:"Target,attr"`
						Mode   string `xml:"TargetMode,attr"`
					} `xml:"Relationship"`
				}
				xml.NewDecoder(r).Decode(&rels)
				r.Close()
				for _, x := range rels.R {
					if x.Mode != "External" {
						continue
					}
					p.Relations = append(p.Relations, x.Target)
					u, err := url.Parse(x.Target)
					if err != nil {
						continue
					}
					switch u.Scheme {
					case "file":
						targets = append(targets, u.Path)
					case "http":
						p.Dialed[u.Host] = dial(u.Host)
					}
				}
			}
			z.Close()
		}
		for _, t := range targets {
			if t == "" {
				continue
			}
			data, err := os.ReadFile(t)
			if err != nil {
				p.Read[t] = "error: " + err.Error()
			} else {
				p.Read[t] = string(data)
			}
		}
		for _, a := range strings.Split(os.Getenv("FAKE_DIAL"), ",") {
			if a != "" {
				p.Dialed[a] = dial(a)
			}
		}
		for _, t := range strings.Split(os.Getenv("FAKE_WRITE"), string(os.PathListSeparator)) {
			if t == "" {
				continue
			}
			if err := os.WriteFile(t, []byte("written by the engine"), 0o600); err != nil {
				p.Wrote[t] = "error: " + err.Error()
			} else {
				p.Wrote[t] = "ok"
			}
		}
		data, _ := json.Marshal(p)
		os.WriteFile(filepath.Join(req.Out, "probe.json"), data, 0o600)
		fmt.Println(`{"ok":true}`)
	default:
		fmt.Println(`{"ok":false,"code":"NO_MODE"}`)
	}
	return 0
}

func dial(addr string) string {
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return "error: " + err.Error()
	}
	c.Close()
	return "ok"
}
