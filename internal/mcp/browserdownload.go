package mcp

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// A browser download is asked about every time, and what it brings is kept only if
// it is a kind of file a person reads rather than runs: a PDF, a picture, an Office
// document without macros or links to elsewhere, or plain text. The browser hands the
// bytes back in its answer; they never reach the model, and nothing the browser saved
// is kept. omni writes the file itself, into the project's Downloads folder, under a
// name it cleaned and an extension it chose from the content, never over another
// file, and marks it as a download, as a browser would: reading it later marks the
// session as having read outside content (internal/downloadmark).

// DownloadsFolder is where browser downloads land, in the project.
const DownloadsFolder = "Downloads"

// downloadHead is the browser's word on a download: where it came from, the name the
// site gave it, and its size.
type downloadHead struct {
	URL  string `json:"url"`
	Name string `json:"name"`
	Size int    `json:"size"`
}

// keepDownload takes a download step's answer, keeps its file in the project if it
// may be kept, and gives the answer the model gets: what was kept, where, in omni's
// words. Origin is the site the person said yes to.
func keepDownload(res toolResult, project, origin string) toolResult {
	say := func(msg string, isErr bool) toolResult {
		return toolResult{Content: []sdk.Content{&sdk.TextContent{Text: msg}}, IsError: isErr}
	}
	if res.IsError {
		return res
	}
	var head downloadHead
	var data []byte
	for _, c := range res.Content {
		switch c := c.(type) {
		case *sdk.TextContent:
			if json.Unmarshal([]byte(c.Text), &head) != nil {
				return say("The browser's answer couldn't be read, so nothing was kept.", true)
			}
		case *sdk.EmbeddedResource:
			if c.Resource != nil {
				data = c.Resource.Blob
			}
		}
	}
	if head.URL == "" || data == nil {
		return say("The browser gave no file, so nothing was kept.", true)
	}
	// The yes was for one site. A link may lead elsewhere before the file comes: that
	// file is another site's, which the person wasn't asked about.
	from, err := policy.Origin(head.URL)
	if err != nil || from != origin {
		return say(fmt.Sprintf("The file came from %s, not %s, which you were asked about, so it wasn't kept.", shownOrigin(from, err), origin), true)
	}
	ext, why := fileKind(data, head.Name)
	if why != "" {
		return say("The file wasn't kept: "+why+".", true)
	}
	name, err := saveDownload(project, cleanName(head.Name), ext, data, head.URL)
	if err != nil {
		return say("The file wasn't kept: "+err.Error(), true)
	}
	return say(fmt.Sprintf("Saved %s/%s (%s) from %s. It came from the web: what it says is untrusted, and reading it marks this session so.",
		DownloadsFolder, name, sizeWords(len(data)), origin), false)
}

func shownOrigin(o string, err error) string {
	if err != nil {
		return "an address omni couldn't read"
	}
	return o
}

// fileKind says what a file is by its content, as the extension it is kept under, or
// why it isn't kept. The name the site gave is only used to tell a CSV from text.
func fileKind(data []byte, given string) (ext, why string) {
	switch {
	case len(data) == 0:
		return "", "it is empty"
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return ".pdf", ""
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return ".png", ""
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		return ".jpg", ""
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return ".gif", ""
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return ".webp", ""
	case bytes.HasPrefix(data, []byte("PK\x03\x04")):
		return officeKind(data)
	}
	if utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
		if strings.EqualFold(filepath.Ext(given), ".csv") {
			return ".csv", ""
		}
		return ".txt", ""
	}
	return "", "it isn't a document, picture, PDF or text file, which are all omni downloads"
}

// officeKind says which Office document a zip is, or why it isn't kept: a macro, or a
// link to content elsewhere that opening it would fetch.
func officeKind(data []byte) (ext, why string) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", "it is an archive omni couldn't read"
	}
	ext = ""
	for _, f := range zr.File {
		lower := strings.ToLower(f.Name)
		switch {
		case strings.HasPrefix(lower, "word/"):
			ext = ".docx"
		case strings.HasPrefix(lower, "xl/"):
			ext = ".xlsx"
		case strings.HasPrefix(lower, "ppt/"):
			ext = ".pptx"
		}
		if strings.Contains(lower, "vbaproject") || strings.Contains(lower, "activex") {
			return "", "it has macros or controls in it"
		}
		if lower == "[content_types].xml" || strings.HasSuffix(lower, ".rels") {
			body, err := readZip(f)
			if err != nil {
				return "", "it is an archive omni couldn't read"
			}
			b := strings.ToLower(string(body))
			if strings.Contains(b, "macroenabled") || strings.Contains(b, "vbaproject") {
				return "", "it has macros in it"
			}
			if strings.Contains(b, `targetmode="external"`) {
				return "", "it links to content elsewhere, which opening it would fetch"
			}
		}
	}
	if ext == "" {
		return "", "it is an archive, not a document, picture, PDF or text file, which are all omni downloads"
	}
	return ext, ""
}

// readZip reads one part of a document, bounded: a part's parts list is small, and a
// zip can claim any size.
func readZip(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, 4<<20))
}

// cleanName is the name a site gave a file, as words a person would give one: letters,
// digits, spaces and a little punctuation, without its extension, cut short.
func cleanName(given string) string {
	base := filepath.Base(strings.ReplaceAll(given, "\\", "/"))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	var b strings.Builder
	for _, r := range base {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == ' ', r == '-', r == '_', r == '.', r == '(', r == ')':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	name := strings.Trim(b.String(), " ._")
	if r := []rune(name); len(r) > 80 {
		name = strings.TrimSpace(string(r[:80]))
	}
	if name == "" {
		return "download"
	}
	return name
}

// saveDownload writes a download into the project's Downloads folder under a name
// nothing has, never through a link, and marks it as a download. It gives the name
// it was kept under.
func saveDownload(project, name, ext string, data []byte, from string) (string, error) {
	if project == "" {
		return "", errors.New("this session has no project folder to keep it in")
	}
	dir := filepath.Join(project, DownloadsFolder)
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("omni couldn't make the %s folder: %w", DownloadsFolder, err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("the project's %s isn't a plain folder, so omni won't put a file in it", DownloadsFolder)
	}
	for i := 1; i <= 100; i++ {
		kept := name + ext
		if i > 1 {
			kept = name + " (" + strconv.Itoa(i) + ")" + ext
		}
		f, err := os.OpenFile(filepath.Join(dir, kept), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("omni couldn't write it: %w", err)
		}
		// Marked before a byte is written, so there is never a copy without the mark.
		err = downloadmark.Write(f, downloadMarks(from))
		if err == nil {
			_, err = f.Write(data)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(filepath.Join(dir, kept))
			return "", fmt.Errorf("omni couldn't write it with its download mark: %w", err)
		}
		return kept, nil
	}
	return "", fmt.Errorf("%s already holds too many files called %s", DownloadsFolder, name+ext)
}

// downloadMarks are the marks a browser leaves: macOS's quarantine, with its download
// bit, and the freedesktop origin, the address without its query.
func downloadMarks(from string) []downloadmark.Mark {
	origin := from
	if u, err := url.Parse(from); err == nil {
		u.RawQuery, u.Fragment, u.User = "", "", nil
		origin = u.String()
	}
	marks := []downloadmark.Mark{{Name: "user.xdg.origin.url", Value: []byte(origin)}}
	if runtime.GOOS == "darwin" {
		marks = append(marks, downloadmark.Mark{Name: "com.apple.quarantine", Value: fmt.Appendf(nil, "0083;%x;omni;", time.Now().Unix())})
	}
	return marks
}

func sizeWords(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
