package mcp

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/event"
)

func office(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, body := range parts {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestOnlyFilesAPersonReadsAreKept(t *testing.T) {
	t.Parallel()
	docx := office(t, map[string]string{"[Content_Types].xml": okTypes, "word/document.xml": "<w:document/>", "_rels/.rels": `<Relationships/>`})
	linked := office(t, map[string]string{"[Content_Types].xml": okTypes, "word/document.xml": "<w:document/>", "word/_rels/document.xml.rels": `<Relationship TargetMode="External" Target="https://x.example/t"/>`})
	macro := office(t, map[string]string{"[Content_Types].xml": okTypes, "word/document.xml": "<w:document/>", "word/vbaProject.bin": "x"})
	plainZip := office(t, map[string]string{"a.txt": "a"})
	for _, c := range []struct {
		name  string
		data  []byte
		given string
		ext   string
	}{
		{"pdf", []byte("%PDF-1.7 ..."), "x.exe", ".pdf"},
		{"png", []byte("\x89PNG\r\n\x1a\nrest"), "a.png", ".png"},
		{"jpeg", []byte("\xff\xd8\xff\xe0rest"), "a", ".jpg"},
		{"webp", []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), "", ".webp"},
		{"csv", []byte("a,b\n1,2\n"), "hours.CSV", ".csv"},
		{"csv negative numbers", []byte("a;b\n-1.5;+2\n"), "hours.csv", ".csv"},
		{"csv formula", []byte("a,b\n1,=HYPERLINK(\"x\")\n"), "hours.csv", ".txt"},
		{"csv quoted formula", []byte("a,b\n1, \"@SUM(1)\"\n"), "hours.csv", ".txt"},
		{"csv tab formula", []byte("a\t-cmd|x\n"), "hours.csv", ".txt"},
		{"csv byte order mark", []byte("\ufeff=WEBSERVICE(\"http://x\"),b\n"), "hours.csv", ".txt"},
		{"csv separator line", []byte("sep=!\na!=cmd\n"), "hours.csv", ".txt"},
		{"csv pipes", []byte("a|=cmd\n"), "hours.csv", ".txt"},
		{"csv hidden character", []byte("a,\u200b=1+1x\n"), "hours.csv", ".txt"},
		// Excel reads a file that starts "ID" as SYLK, whose formulas need no sign.
		{"csv that is sylk", []byte("ID;P\r\nC;X1;Y1;K0;EEXEC(\"x\")\r\nE\r\n"), "report.csv", ".txt"},
		{"csv sylk after a mark", []byte("\ufeffID,name\n1,a\n"), "report.csv", ".txt"},
		{"csv control character", []byte("a,\x1f=cmd|x\n"), "hours.csv", ".txt"},
		{"csv lower-case id", []byte("id,name\n1,a\n"), "report.csv", ".csv"},
		{"text", []byte("plain words"), "notes.sh", ".txt"},
		{"docx", docx, "form.docx", ".docx"},
		{"linked docx", linked, "form.docx", ""},
		{"macro docx", macro, "form.docm", ""},
		{"zip", plainZip, "a.zip", ""},
		{"binary", []byte("\x7fELF\x00\x01"), "a", ""},
		{"empty", nil, "a", ""},
	} {
		ext, why := fileKind(c.data, c.given)
		if ext != c.ext || (c.ext == "") == (why == "") {
			t.Errorf("%s: %q, %q", c.name, ext, why)
		}
	}
}

func TestANameIsCleanedAndNothingIsOverwritten(t *testing.T) {
	t.Parallel()
	for given, want := range map[string]string{
		"../../etc/passwd":       "passwd",
		"Opening hours.pdf":      "Opening hours",
		"..\\..\\x.exe":          "x",
		"‮gnp.exe":               "gnp",
		"":                       "download",
		"a/b/.hidden":            "download",
		strings.Repeat("a", 200): strings.Repeat("a", 80),
	} {
		if got := cleanName(given); got != want {
			t.Errorf("cleanName(%q) = %q, want %q", given, got, want)
		}
	}
	project := t.TempDir()
	for i, want := range []string{"hours.pdf", "hours (2).pdf"} {
		name, err := saveDownload(project, DownloadsFolder, "hours", ".pdf", []byte("%PDF-1"), "https://museum.example/hours.pdf?k=1")
		if err != nil || name != want {
			t.Fatalf("save %d: %q %v", i, name, err)
		}
	}
	marked, err := downloadmark.Path(filepath.Join(project, DownloadsFolder, "hours.pdf"))
	if err != nil || !marked {
		t.Errorf("not marked as a download: %v %v", marked, err)
	}
	// A Downloads that is a link to elsewhere is refused.
	other := t.TempDir()
	linked := t.TempDir()
	if err := os.Symlink(other, filepath.Join(linked, DownloadsFolder)); err != nil {
		t.Fatal(err)
	}
	if _, err := saveDownload(linked, DownloadsFolder, "x", ".pdf", []byte("%PDF-1"), "https://a.example/x"); err == nil {
		t.Error("saved through a linked Downloads")
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Errorf("wrote through the link: %v", entries)
	}
	// A link where the file would go is neither followed nor written over.
	target := filepath.Join(other, "target.pdf")
	if err := os.Symlink(target, filepath.Join(project, DownloadsFolder, "trap.pdf")); err != nil {
		t.Fatal(err)
	}
	if name, err := saveDownload(project, DownloadsFolder, "trap", ".pdf", []byte("%PDF-1"), "https://a.example/x"); err != nil || name != "trap (2).pdf" {
		t.Errorf("saved as %q, %v", name, err)
	}
	if _, err := os.Lstat(target); err == nil {
		t.Error("wrote through a link in Downloads")
	}
}

func TestADownloadAsksAndKeepsOnlyADocumentFromTheSiteAskedAbout(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	project := t.TempDir()
	l.env.Workspace = project
	// A page that starts a download by itself gets nothing kept.
	l.text("browser_navigate", map[string]any{"url": site.url("/autodl")})
	l.text("browser_navigate", map[string]any{"url": site.url("/files")})
	read := l.text("browser_read", map[string]any{})
	asked := l.gate.count()
	out := l.text("browser_download", map[string]any{"ref": ref(t, read, "Opening hours")})
	if l.gate.count() != asked+1 || !strings.Contains(out, "Saved Downloads/file.pdf") {
		t.Fatalf("asked %d, got %s", l.gate.count()-asked, out)
	}
	if a := l.lastAction(); a.Class != "download" {
		t.Errorf("judged %+v", a)
	}
	if marked, err := downloadmark.Path(filepath.Join(project, DownloadsFolder, "file.pdf")); err != nil || !marked {
		t.Errorf("not marked: %v %v", marked, err)
	}
	read = l.text("browser_read", map[string]any{})
	if out := l.text("browser_download", map[string]any{"ref": ref(t, read, "Tool")}); !strings.Contains(out, "wasn't kept") {
		t.Errorf("a program was kept: %s", out)
	}
	read = l.text("browser_read", map[string]any{})
	// The link is the site's own, and redirects to another: the browser reports where
	// the file came from after the redirect, so it isn't kept.
	if out := l.text("browser_download", map[string]any{"ref": ref(t, read, "Mirror")}); !strings.Contains(out, "The file came from "+site.other.URL) {
		t.Errorf("another site's file, by a redirect, was kept: %s", out)
	}
	// A no keeps nothing.
	l.gate.answer = "reject_once"
	read = l.text("browser_read", map[string]any{})
	l.text("browser_download", map[string]any{"ref": ref(t, read, "Opening hours")})
	entries, _ := os.ReadDir(filepath.Join(project, DownloadsFolder))
	if len(entries) != 1 {
		t.Errorf("kept %d files", len(entries))
	}
}

// A PDF a site shows in the browser, rather than sends as an attachment, is saved
// when the person says yes to downloading it, from a link in the same tab or one
// that opens a new tab.
func TestAPDFTheBrowserWouldShowIsSaved(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	project := t.TempDir()
	l.env.Workspace = project
	for i, link := range []string{"Get the map", "Map in a new tab"} {
		l.text("browser_navigate", map[string]any{"url": site.url("/pdfs")})
		read := l.text("browser_read", map[string]any{})
		out := l.text("browser_download", map[string]any{"ref": ref(t, read, link)})
		want := "Saved Downloads/map.pdf"
		if i > 0 {
			want = "Saved Downloads/map (2).pdf"
		}
		if !strings.Contains(out, want) {
			t.Fatalf("%s: %s", link, out)
		}
	}
	got, err := os.ReadFile(filepath.Join(project, DownloadsFolder, "map.pdf"))
	if err != nil || string(got) != mapPDF {
		t.Fatalf("saved %q, %v", got, err)
	}
	if marked, err := downloadmark.Path(filepath.Join(project, DownloadsFolder, "map (2).pdf")); err != nil || !marked {
		t.Errorf("a PDF from a new tab wasn't marked as downloaded: %v %v", marked, err)
	}
	// Named by the agent, it is kept in the task's folder under that name, cleaned,
	// which the question shows before the yes.
	l.text("browser_navigate", map[string]any{"url": site.url("/pdfs")})
	read := l.text("browser_read", map[string]any{})
	asked := l.gate.count()
	out := l.text("browser_download", map[string]any{"ref": ref(t, read, "Get the map"), "save_as": "../Museum floor plan.exe"})
	if !strings.Contains(out, "Saved Museum floor plan.pdf") || l.gate.count() != asked+1 {
		t.Fatalf("named download: %s", out)
	}
	if c := l.gate.last().Subject.Consequence; c == nil || !slices.Contains(c.Values, event.ConsequenceValue{Label: event.ValueSavedAs, Value: "Museum floor plan"}) {
		t.Errorf("the name wasn't in the question: %+v", c)
	}
	if got, err := os.ReadFile(filepath.Join(project, "Museum floor plan.pdf")); err != nil || string(got) != mapPDF {
		t.Fatalf("saved %q, %v", got, err)
	}
	if marked, err := downloadmark.Path(filepath.Join(project, "Museum floor plan.pdf")); err != nil || !marked {
		t.Errorf("not marked: %v %v", marked, err)
	}
	// Going to the PDF itself saves nothing: the agent is told it's a file.
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/map.pdf")}); !strings.Contains(out, "a file to save, not a page. Use browser_download") {
		t.Errorf("navigate to a PDF: %s", out)
	}
}

// A file that keeps coming is stopped once it passes the cap on disk, not kept whole
// first: a page can't fill the disk, or hold the step, by never ending one.
func TestADownloadIsStoppedAtTheCapAsItComes(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	profile := filepath.Join(shortDir(t), "profile")
	l := newLive(t, site, profile, false)
	l.env.Workspace = t.TempDir()
	l.text("browser_navigate", map[string]any{"url": site.url("/endless")})
	read := l.text("browser_read", map[string]any{})
	if out := l.text("browser_download", map[string]any{"ref": ref(t, read, "Endless file")}); !strings.Contains(out, "over 10 MB") {
		t.Fatalf("an endless file: %s", out)
	}
	if sent := site.sent.Load(); sent >= 40 {
		t.Errorf("the browser took %d MB before it stopped", sent)
	}
	if entries, _ := os.ReadDir(filepath.Join(profile, "omni-downloads")); len(entries) != 0 {
		t.Errorf("left on disk: %v", entries)
	}
}

// A download link in another site's frame is that site's offer of the file: the
// question names the frame's site and the page around it, whichever site the file is
// from, and no grant rides on it.
func TestADownloadInAnotherSitesFrameNamesTheFrame(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.env.Workspace = t.TempDir()
	l.gate.answer = event.RejectOnce
	l.text("browser_navigate", map[string]any{"url": site.url("/framed-download")})
	var read string
	for range 50 {
		if read = l.text("browser_read", map[string]any{}); strings.Contains(read, "Page file") {
			break
		}
	}
	// The frame's own file: its site heads the question, the page is named around it.
	if n, out := l.asked("browser_download", map[string]any{"ref": ref(t, read, "Frame file")}); n != 1 {
		t.Fatalf("asked %d: %s", n, out)
	}
	asked := l.gate.last()
	if c := asked.Subject.Consequence; c == nil || c.Site != site.other.URL || c.Frame != "" || c.Inside != site.main.URL || c.Grants != "" {
		t.Errorf("the frame's file asked with %+v", c)
	}
	if !strings.Contains(asked.Title, "inside a page of “"+site.main.URL+"”") {
		t.Errorf("%s", asked.Title)
	}
	// The page's file, by the frame's link: the frame is named, not passed over.
	read = l.text("browser_read", map[string]any{})
	if n, out := l.asked("browser_download", map[string]any{"ref": ref(t, read, "Page file")}); n != 1 {
		t.Fatalf("asked %d: %s", n, out)
	}
	asked = l.gate.last()
	if c := asked.Subject.Consequence; c == nil || c.Site != site.main.URL || c.Frame != site.other.URL || c.Grants != "" {
		t.Errorf("the page's file asked with %+v", c)
	}
	if !strings.Contains(asked.Title, "Download a file from “"+site.main.URL+"”, from a link in a frame of “"+site.other.URL+"”") {
		t.Errorf("%s", asked.Title)
	}
}
