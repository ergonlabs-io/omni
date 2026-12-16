package mcp

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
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
	docx := office(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": "<w:document/>", "_rels/.rels": `<Relationships/>`})
	linked := office(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": "<w:document/>", "word/_rels/document.xml.rels": `<Relationship TargetMode="External" Target="https://x.example/t"/>`})
	macro := office(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": "<w:document/>", "word/vbaProject.bin": "x"})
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
		name, err := saveDownload(project, "hours", ".pdf", []byte("%PDF-1"), "https://museum.example/hours.pdf?k=1")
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
	if _, err := saveDownload(linked, "x", ".pdf", []byte("%PDF-1"), "https://a.example/x"); err == nil {
		t.Error("saved through a linked Downloads")
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Errorf("wrote through the link: %v", entries)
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
	if out := l.text("browser_download", map[string]any{"ref": ref(t, read, "Mirror")}); !strings.Contains(out, "wasn't kept") {
		t.Errorf("another site's file was kept: %s", out)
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
