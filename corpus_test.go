// This test sits at the module root because it is about every corpus in the module.
package omni_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// What a browser showed a session never goes into a corpus (BR-16, the browser
// report's 5.8). Fixtures for browsing come from mock sites, written by hand. A corpus
// is anything under a testdata folder, and in one this refuses:
//
//   - a capture as omni marks one: a "capture" reference, or a picture with
//     "capture": true, or a captures folder
//   - a picture from a browser tool in a recorded request or a session log: omni's own
//     browser, or a wrapped agent's (Claude in Chrome, Playwright, Chrome DevTools,
//     computer use)
//   - a picture in a tool's result whose tool the file doesn't name, as it can't be
//     shown not to be a browser's
//   - a picture file, unless allowedPictures lists it with a reason: a screenshot is
//     the likeliest picture there is, and a file says nothing of where it came from
//
// Credentials are TestCorpusHasNoCredentials's, in internal/record.

// demonstrationFolder is a recorded demonstration's folder, as omni names one.
var demonstrationFolder = regexp.MustCompile(`^rec_[0-9a-f]{16}$`)

// allowedPictures are picture files in a corpus that are known not to be captures, by
// path from the module root, each with why.
var allowedPictures = map[string]string{}

func TestNoCorpusHoldsACaptureOrABrowsersPicture(t *testing.T) {
	problems, files, err := corpusProblems(".")
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("no corpus files found, so nothing was checked")
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// The check itself has to find each kind of thing it refuses, or passing says nothing.
func TestTheCorpusCheckFindsEachKindOfCapture(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00")
	for name, tc := range map[string]struct {
		path string
		data string
		want string
	}{
		"a capture reference in a log": {
			path: "x/testdata/session/log/000001.jsonl",
			data: `{"seq":1,"item":{"kind":"tool_call","tool":"mcp","capture":{"sha256":"ab","size":2}}}` + "\n",
			want: "capture",
		},
		"a picture marked as a capture": {
			path: "x/testdata/log.jsonl",
			data: `{"kind":"tool_call","tool":"read","images":[{"mediaType":"image/png","sha256":"ab","size":3,"capture":true}]}`,
			want: "capture",
		},
		"a captures folder": {
			path: "x/testdata/ses_1/captures/ab",
			data: `"a page"`,
			want: "captures folder",
		},
		"a recorded demonstration's trace": {
			path: "x/testdata/trace.json",
			data: `{"trace_schema":1,"events":[]}`,
			want: "demonstration's trace",
		},
		"a recorded demonstration's journal": {
			path: "x/testdata/journal.jsonl",
			data: `{"op":"event","event":{"seq":1,"t_ms":0,"kind":"click"}}` + "\n",
			want: "demonstration's journal",
		},
		"a recorded demonstration's folder": {
			path: "x/testdata/rec_0123456789abcdef/notes.txt",
			data: "anything",
			want: "demonstration's folder",
		},
		"omni's browser's screenshot in a recorded request": {
			path: "x/testdata/recordings/001.request.json",
			data: `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"mcp","input":{"server":"omni.browser","tool":"browser_screenshot"}}]},` +
				`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBO"}}]}]}]}`,
			want: "browser",
		},
		"Claude in Chrome's screenshot in a recorded request": {
			path: "x/testdata/recordings/002.request.json",
			data: `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t9","name":"mcp__claude-in-chrome__computer","input":{"action":"screenshot"}}]},` +
				`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t9","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBO"}}]}]}]}`,
			want: "browser",
		},
		"a browser's picture in an OpenAI request": {
			path: "x/testdata/openai/001.request.json",
			data: `{"input":[{"type":"function_call","call_id":"c1","name":"mcp","arguments":"{\"server\":\"omni.browser\",\"tool\":\"browser_screenshot\"}"},` +
				`{"type":"function_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"data:image/png;base64,iVBO"}]}]}`,
			want: "browser",
		},
		"a browser's picture in a streamed body": {
			path: "x/testdata/r/001.request.sse",
			data: `data: {"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"browser_take_screenshot","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"data":"x"}}]}]}]}` + "\n\n",
			want: "browser",
		},
		"a browser's picture in a session log": {
			path: "x/testdata/log.jsonl",
			data: `{"kind":"tool_call","tool":"mcp","rawInput":{"server":"omni.browser","tool":"browser_screenshot"},"images":[{"mediaType":"image/png","sha256":"ab","size":3}]}`,
			want: "browser",
		},
		"a picture from a tool the file doesn't name": {
			path: "x/testdata/recordings/003.request.json",
			data: `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"gone","content":[{"type":"image","source":{"data":"x"}}]}]}]}`,
			want: "can't name",
		},
		"a picture file": {
			path: "x/testdata/page.png",
			data: string(png),
			want: "picture file",
		},
		"a picture file with another name": {
			path: "x/testdata/blob",
			data: string(png),
			want: "picture file",
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, tc.path, tc.data)
			problems, files, err := corpusProblems(root)
			if err != nil {
				t.Fatal(err)
			}
			if files != 1 || len(problems) == 0 || !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Fatalf("%d files, problems %q, want one about %q", files, problems, tc.want)
			}
		})
	}
}

// What isn't a browser's goes through: a read of a file that is a picture, a person's
// attached picture, and the words "capture" and "browser" in text.
func TestTheCorpusCheckLeavesOtherPicturesAlone(t *testing.T) {
	root := t.TempDir()
	write(t, root, "x/testdata/001.request.json", `{"messages":[`+
		`{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBO"}},{"type":"text","text":"capture this browser"}]},`+
		`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"read","input":{"path":"a.png"}}]},`+
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"data":"x"}}]}]}]}`)
	write(t, root, "x/testdata/log.jsonl", `{"kind":"tool_call","tool":"read","images":[{"mediaType":"image/png","sha256":"ab","size":3}],"capture":null}`+"\n"+`not json at all`+"\n")
	write(t, root, "x/notcorpus/captures/ab", "anything: this isn't a corpus")
	problems, files, err := corpusProblems(root)
	if err != nil {
		t.Fatal(err)
	}
	if files != 2 || len(problems) != 0 {
		t.Fatalf("%d files, problems %q", files, problems)
	}
}

func write(t *testing.T, root, rel, data string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// corpusProblems checks every file under a testdata folder below root, and says how
// many it checked.
func corpusProblems(root string) (problems []string, files int, err error) {
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "dist", ".claude":
				if rel != "." {
					return filepath.SkipDir
				}
			}
			return nil
		}
		parts := strings.Split(rel, "/")
		i := slices.Index(parts, "testdata")
		if i < 0 || !d.Type().IsRegular() {
			return nil
		}
		files++
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, p := range fileProblems(parts[i+1:], rel, data) {
			problems = append(problems, rel+": "+p)
		}
		return nil
	})
	return problems, files, err
}

// fileProblems is what one corpus file holds that it mustn't. inside is its path
// below the testdata folder.
func fileProblems(inside []string, rel string, data []byte) []string {
	var out []string
	if slices.Contains(inside[:len(inside)-1], "captures") {
		out = append(out, "a session's captures folder")
	}
	// A person's recorded demonstration (TEACH-03) holds what they did on a site and
	// references into what it showed: no corpus is made from one, by folder or shape.
	if slices.ContainsFunc(inside[:len(inside)-1], demonstrationFolder.MatchString) {
		out = append(out, "a recorded demonstration's folder")
	}
	if isPicture(rel, data) {
		if _, ok := allowedPictures[rel]; !ok {
			out = append(out, "a picture file, which could be a screenshot: list it in allowedPictures with why it isn't one")
		}
		return out
	}
	s := &scan{browserCalls: map[string]bool{}, calls: map[string]bool{}}
	for _, v := range jsonValues(data) {
		s.walk(v)
	}
	out = append(out, s.problems...)
	for _, id := range s.pictured {
		switch {
		case s.browserCalls[id]:
			out = append(out, fmt.Sprintf("a picture from a browser tool, in the result of call %q", id))
		case !s.calls[id]:
			out = append(out, fmt.Sprintf("a picture in the result of call %q, whose tool the file can't name", id))
		}
	}
	return out
}

func isPicture(rel string, data []byte) bool {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".heic":
		return true
	}
	return strings.HasPrefix(http.DetectContentType(data), "image/")
}

// jsonValues is every JSON value in data: the whole of it, or each line of JSON
// lines, or each data line of a stream.
func jsonValues(data []byte) []any {
	var v any
	if json.Unmarshal(data, &v) == nil {
		return []any{v}
	}
	var out []any
	lines := bufio.NewScanner(bytes.NewReader(data))
	lines.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for lines.Scan() {
		line := bytes.TrimSpace(lines.Bytes())
		line = bytes.TrimPrefix(line, []byte("data:"))
		var v any
		if json.Unmarshal(bytes.TrimSpace(line), &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

// scan is what a walk of one file's JSON has found.
type scan struct {
	problems     []string
	calls        map[string]bool // every tool call the file names
	browserCalls map[string]bool // the browser's among them
	pictured     []string        // calls whose result holds a picture
}

func (s *scan) walk(v any) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			s.walk(e)
		}
	case map[string]any:
		s.object(x)
		for _, e := range x {
			s.walk(e)
		}
	}
}

func (s *scan) object(m map[string]any) {
	switch c := m["capture"].(type) {
	case bool:
		if c {
			s.problems = append(s.problems, "a picture marked as a capture")
		}
	case map[string]any:
		s.problems = append(s.problems, "a capture reference")
	}
	str := func(k string) string { v, _ := m[k].(string); return v }
	if _, ok := m["trace_schema"]; ok {
		s.problems = append(s.problems, "a recorded demonstration's trace")
	}
	if ev, ok := m["event"].(map[string]any); ok && str("op") == "event" {
		if _, ok := ev["t_ms"]; ok {
			s.problems = append(s.problems, "a recorded demonstration's journal")
		}
	}
	switch {
	case str("type") == "tool_use":
		s.call(str("id"), str("name"), m["input"])
	case str("type") == "function_call":
		s.call(str("call_id"), str("name"), m["arguments"])
	case str("type") == "tool_result" && hasPicture(m["content"]):
		s.pictured = append(s.pictured, str("tool_use_id"))
	case str("type") == "function_call_output" && hasPicture(m["output"]):
		s.pictured = append(s.pictured, str("call_id"))
	case str("kind") == "tool_call":
		if images, _ := m["images"].([]any); len(images) > 0 && isBrowserTool(str("tool"), m["rawInput"]) {
			s.problems = append(s.problems, "a picture from a browser tool, on a session log's tool call")
		}
	}
}

func (s *scan) call(id, name string, input any) {
	s.calls[id] = true
	if isBrowserTool(name, input) {
		s.browserCalls[id] = true
	}
}

// hasPicture says whether a tool's result holds a picture, in either dialect.
func hasPicture(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.HasPrefix(x, "data:image/")
	case []any:
		return slices.ContainsFunc(x, hasPicture)
	case map[string]any:
		if t, _ := x["type"].(string); t == "image" || t == "input_image" {
			return true
		}
		for _, e := range x {
			if hasPicture(e) {
				return true
			}
		}
	}
	return false
}

// isBrowserTool says whether a call drives a browser or a screen: omni's own browser
// server through the mcp tool, or a wrapped agent's browser or computer-use tools.
func isBrowserTool(name string, input any) bool {
	lower := strings.ToLower(name)
	for _, word := range []string{"browser", "chrome", "playwright", "puppeteer", "screenshot"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	if lower == "computer" || strings.HasPrefix(lower, "computer_") {
		return true
	}
	if lower != "mcp" {
		return false
	}
	if s, ok := input.(string); ok {
		var m any
		if json.Unmarshal([]byte(s), &m) != nil {
			return true // can't tell what it called, so it could have been the browser
		}
		input = m
	}
	m, _ := input.(map[string]any)
	server, _ := m["server"].(string)
	tool, _ := m["tool"].(string)
	return strings.Contains(strings.ToLower(server), "browser") || strings.HasPrefix(tool, "browser_")
}
