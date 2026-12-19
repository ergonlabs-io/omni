package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"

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
//
// saveAs is the name the agent asked to keep it under, cleaned (savedAs): then it is
// kept in the task's folder itself, as the person was shown before the yes, so it
// needs no moving afterwards. Without one it goes in Downloads under the site's name.
func keepDownload(res toolResult, project, origin, saveAs string) toolResult {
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
	folder, name := DownloadsFolder, cleanName(head.Name)
	if saveAs != "" {
		folder, name = "", saveAs
	}
	kept, err := saveDownload(project, folder, name, ext, data, head.URL)
	if err != nil {
		return say("The file wasn't kept: "+err.Error(), true)
	}
	if folder != "" {
		kept = folder + "/" + kept
	}
	return say(fmt.Sprintf("Saved %s (%s) from %s, in the task's folder. It came from the web: what it says is untrusted, and reading it marks this session so.",
		kept, sizeWords(len(data)), origin), false)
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
		// A spreadsheet opens a CSV's cells as formulas: one that starts as a formula
		// would, and isn't a number, could run or fetch when the file is opened. Such a
		// file is kept as text.
		if strings.EqualFold(filepath.Ext(given), ".csv") && !csvFormulas(data) {
			return ".csv", ""
		}
		return ".txt", ""
	}
	return "", "it isn't a document, picture, PDF or text file, which are all omni downloads"
}

// csvFormulas says a CSV has a cell a spreadsheet would read as a formula, split on
// any separator one might guess: a comma, a semicolon or a tab.
func csvFormulas(data []byte) bool {
	text := string(data)
	// A file that starts "ID" is read by Excel as SYLK, whatever its name, and SYLK
	// carries macros and DDE in cells that start with no sign at all.
	if start := strings.TrimLeftFunc(strings.TrimPrefix(text, "\ufeff"), func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) }); strings.HasPrefix(start, "ID") {
		return true
	}
	// A first line "sep=" tells Excel the separator, which could be any character.
	if first, _, _ := strings.Cut(strings.TrimPrefix(text, "\ufeff"), "\n"); strings.HasPrefix(strings.ToLower(strings.TrimSpace(first)), "sep=") {
		return true
	}
	cells := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || r == '\t' || r == '\n' || r == '\r' || r == '|' })
	for _, cell := range cells {
		// A byte order mark, or any other character that draws nothing, is dropped
		// before the first one a spreadsheet reads.
		c := strings.TrimLeftFunc(cell, func(r rune) bool {
			return r == ' ' || r == '"' || r == '\'' || r == '\ufeff' || unicode.Is(unicode.Cf, r) || unicode.IsControl(r) || unicode.IsSpace(r)
		})
		if c == "" || !strings.ContainsRune("=+-@\uff1d\uff0b\uff0d\uff20", []rune(c)[0]) {
			continue
		}
		if _, err := strconv.ParseFloat(strings.TrimRight(c, " \"'"), 64); err != nil {
			return true
		}
	}
	return false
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

// savedAs is the name the agent asked a download to be kept under, cleaned as a
// site's name is, or "" for none.
func savedAs(in input) string {
	var a struct {
		SaveAs string `json:"save_as"`
	}
	if json.Unmarshal(in.Arguments, &a) != nil || strings.TrimSpace(a.SaveAs) == "" {
		return ""
	}
	return cleanName(a.SaveAs)
}

// saveDownload writes a download into folder in the project (Downloads, or "" for the
// project itself) under a name nothing has, never through a link, and marks it as a
// download. It gives the name it was kept under.
func saveDownload(project, folder, name, ext string, data []byte, from string) (string, error) {
	if project == "" {
		return "", errors.New("this session has no project folder to keep it in")
	}
	dir, called := project, "task's folder"
	if folder != "" {
		dir, called = filepath.Join(project, folder), folder+" folder"
		if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("omni couldn't make the %s: %w", called, err)
		}
	}
	// The folder is opened once, not followed if it is a link, and the file made in
	// that open folder: a link put in its place after the check has nothing to catch.
	dfd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("the %s isn't a plain folder, so omni won't put a file in it", called)
	}
	defer unix.Close(dfd)
	for i := 1; i <= 100; i++ {
		kept := name + ext
		if i > 1 {
			kept = name + " (" + strconv.Itoa(i) + ")" + ext
		}
		fd, err := unix.Openat(dfd, kept, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("omni couldn't write it: %w", err)
		}
		f := os.NewFile(uintptr(fd), filepath.Join(dir, kept))
		// Marked before a byte is written, so there is never a copy without the mark.
		err = downloadmark.Write(f, downloadMarks(from))
		if err == nil {
			_, err = f.Write(data)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = unix.Unlinkat(dfd, kept, 0)
			return "", fmt.Errorf("omni couldn't write it with its download mark: %w", err)
		}
		return kept, nil
	}
	return "", fmt.Errorf("the %s already holds too many files called %s", called, name+ext)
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
