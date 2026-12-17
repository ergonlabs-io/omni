package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

const setupHelp = `omni setup — install the document engine, the browser driver or Chrome for Testing

USAGE
    omni setup [status]
    omni setup documents [--yes] [--archive <file>]
    omni setup browser   [--yes] [--archive <file>]
    omni setup chrome    [--yes] [--archive <file>]       (macOS)

omni opens Word, Excel and PowerPoint files with its document engine, and drives
a browser with its browser driver. Each is a bundle of Node and pinned packages,
kept in ~/.omni/servers. The desktop app installs both when it starts. With the
CLI alone, this installs them.

Both run on a pinned Node runtime, installed once for the two.

documents and browser say what they download, from where and how much, and ask
before fetching anything. The download is this omni's own release on GitHub. Each
file is kept only if its size and SHA-256 are the ones compiled into this omni,
and what it unpacks to is checked against the pinned manifest as well.

With no network here, download the files it names on a machine that has one, and
install them with --archive, once for each. The same checks apply to a file from
anywhere.

chrome, on macOS, installs omni's own Chrome for Testing, Google's build of Chrome
for automated use. Real websites run only in it, never in your own Chrome, which has
your links: macOS would open a link you click elsewhere in whichever Chrome is
running. Signed out, its profile is emptied every time it starts and it never
touches your Keychain; a browser that keeps sign-ins does so under its own Keychain
item ("Chromium Safe Storage"), never your Chrome's. It comes from Google's
chrome-for-testing-public storage at the URL this omni pins, about 200 MB, and is
kept only if its size and SHA-256 are the pinned ones. It doesn't update itself:
omni warns once it is 30 days old and stops keeping sign-ins in it at 90, until a
newer omni pins a newer one.

status says which are installed. For Chrome for Testing it hashes every file,
which takes a few seconds.

FLAGS
    --yes               download without asking, having read what it downloads
    --archive <file>    install from this file instead of downloading; give it
                        once for each file
`

func runSetup(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Fprint(os.Stdout, setupHelp)
		return exitOK
	}
	home, err := config.Home()
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	items := bundles.ForThisBuild(filepath.Join(home, "servers"))
	if c, ok := bundles.Chrome(filepath.Join(home, "servers")); ok {
		items = append(items, c)
	}
	if len(args) == 0 || args[0] == "status" {
		return setupStatus(os.Stdout, items)
	}
	var it *bundles.Item
	for i := range items {
		if items[i].Word == args[0] {
			it = &items[i]
		}
	}
	if it == nil {
		if args[0] == "chrome" {
			errorf("setup: omni uses its own Chrome for Testing only on macOS")
			return exitUnavailable
		}
		if args[0] == "documents" || args[0] == "browser" {
			errorf("setup: this build of omni has no %s for this platform", args[0])
			return exitUnavailable
		}
		errorf("setup: unknown argument %q: use documents, browser, chrome or status", args[0])
		return exitUsage
	}
	o := setupOptions{version: version}
	rest := args[1:]
	for len(rest) > 0 {
		switch {
		case rest[0] == "--yes":
			o.yes = true
		case rest[0] == "--archive" && len(rest) > 1:
			o.archives = append(o.archives, rest[1])
			rest = rest[1:]
		case strings.HasPrefix(rest[0], "--archive="):
			o.archives = append(o.archives, strings.TrimPrefix(rest[0], "--archive="))
		default:
			errorf("setup %s: unknown argument %q", it.Word, rest[0])
			return exitUsage
		}
		rest = rest[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return setupInstall(ctx, os.Stdin, os.Stdout, os.Stderr, *it, o)
}

func setupStatus(out io.Writer, items []bundles.Item) int {
	if len(items) == 0 {
		fmt.Fprintln(out, "This build of omni has no document engine or browser driver for this platform.")
		return exitOK
	}
	for _, it := range items {
		if it.Chrome != nil {
			chromeStatus(out, *it.Chrome, time.Now())
			continue
		}
		b := it.Bundle
		if b.Present() && (b.Node == nil || b.Node.Present()) {
			fmt.Fprintf(out, "The %s is installed, in %s. Each use checks it against this omni's pins.\n", it.Name, b.Dir())
		} else {
			fmt.Fprintf(out, "The %s isn't installed. omni setup %s installs it (%s).\n", it.Name, it.Word, bundles.SizeText(partsSize(it)))
		}
	}
	return exitOK
}

type setupOptions struct {
	version  string
	yes      bool
	archives []string
	// client and base stand in for GitHub in tests: an archive is fetched from
	// base + "/" + its name.
	client *http.Client
	base   string
}

// alone is a part without the Node runtime it runs on, so that checking it checks
// only itself: the runtime is a part of its own.
func alone(b nodebundle.Bundle) nodebundle.Bundle {
	b.Node = nil
	return b
}

func setupInstall(ctx context.Context, in io.Reader, out, errOut io.Writer, it bundles.Item, o setupOptions) int {
	if it.Chrome != nil {
		return setupChrome(ctx, in, out, errOut, *it.Chrome, o)
	}
	parts := bundles.Parts([]bundles.Item{it})
	if len(o.archives) > 0 {
		return setupFromArchives(out, errOut, it, parts, o.archives)
	}
	var need []bundles.Item
	var urls []string
	var total int64
	for _, p := range parts {
		if b := alone(p.Bundle); b.Present() && b.Verify() == nil {
			continue
		}
		url := ""
		if o.base != "" {
			url = o.base + "/" + p.Bundle.ArchiveName()
		} else {
			u, err := bundles.ReleaseURL(o.version, p.Bundle)
			if err != nil {
				fmt.Fprintf(errOut, "omni: %s. Build it with make %s in an omni checkout, and install it with omni setup %s --archive dist/%s/%s%s.\n",
					capitalize(err.Error()), it.Bundle.Kind, it.Word, it.Bundle.Kind, it.Bundle.ArchiveName(), runtimeArchive(it))
				return exitUnavailable
			}
			url = u
		}
		need = append(need, p)
		urls = append(urls, url)
		total += p.Bundle.Size
	}
	if len(need) == 0 {
		fmt.Fprintf(out, "The %s is already installed, and is the one this omni pins.\n", it.Name)
		return exitOK
	}
	fmt.Fprintf(out, "omni setup %s downloads the %s for this machine, %s in all:\n", it.Word, it.Name, bundles.SizeText(total))
	for i, p := range need {
		fmt.Fprintf(out, "    the %s, %s, from %s\n", p.Name, bundles.SizeText(p.Bundle.Size), urls[i])
	}
	if !o.yes {
		if !atTerminal(in) {
			fmt.Fprintln(errOut, "omni: nothing was downloaded. Run this at a terminal to be asked, or with --yes once you've read the above.")
			return exitUsage
		}
		if !confirm(in, out, total) {
			return exitOK
		}
	}
	for i, p := range need {
		if err := bundles.Download(ctx, o.client, urls[i], alone(p.Bundle)); err != nil {
			if errors.Is(err, bundles.ErrUnreachable) {
				fmt.Fprintf(errOut, "omni: %s. Nothing more was installed. On a machine that can reach it, download %s, bring the files here, and run omni setup %s with --archive <file> for each.\n",
					capitalize(err.Error()), strings.Join(urls[i:], " and "), it.Word)
				return exitUnavailable
			}
			fmt.Fprintf(errOut, "omni: %s. Nothing more was installed, and nothing is tried again on its own.\n", capitalize(err.Error()))
			return exitUnavailable
		}
	}
	fmt.Fprintf(out, "The %s is installed, and is the one this omni pins.\n", it.Name)
	return exitOK
}

// runtimeArchive names the Node runtime's archive too, for a bundle that runs on one.
func runtimeArchive(it bundles.Item) string {
	if n := it.Bundle.Node; n != nil {
		return fmt.Sprintf(" --archive dist/%s/%s", it.Bundle.Kind, n.ArchiveName())
	}
	return ""
}

// setupFromArchives installs the parts from files a person brought, each matched to
// its part by name, or else by size, and checked as a download is.
func setupFromArchives(out, errOut io.Writer, it bundles.Item, parts []bundles.Item, archives []string) int {
	for _, path := range archives {
		info, err := os.Stat(path)
		if err != nil {
			fmt.Fprintf(errOut, "omni: %v\n", err)
			return exitUsage
		}
		var part *bundles.Item
		for i, p := range parts {
			if p.Bundle.ArchiveName() == filepath.Base(path) {
				part = &parts[i]
			}
		}
		for i, p := range parts {
			if part == nil && p.Bundle.Size == info.Size() {
				part = &parts[i]
			}
		}
		if part == nil {
			var names []string
			for _, p := range parts {
				names = append(names, p.Bundle.ArchiveName())
			}
			fmt.Fprintf(errOut, "omni: %s isn't an archive omni setup %s takes, which are %s. Nothing was installed from it.\n", path, it.Word, strings.Join(names, " and "))
			return exitUnavailable
		}
		f, err := os.Open(path)
		if err != nil {
			fmt.Fprintf(errOut, "omni: %v\n", err)
			return exitUsage
		}
		err = alone(part.Bundle).InstallArchive(f)
		f.Close()
		if err != nil {
			fmt.Fprintf(errOut, "omni: %s. Nothing was installed from %s.\n", capitalize(err.Error()), path)
			return exitUnavailable
		}
		fmt.Fprintf(out, "The %s is installed, from %s, and is the one this omni pins.\n", part.Name, path)
	}
	for _, p := range parts {
		if !alone(p.Bundle).Present() {
			fmt.Fprintf(errOut, "omni: the %s also needs the %s: run omni setup %s --archive <file> with %s.\n", it.Name, p.Name, it.Word, p.Bundle.ArchiveName())
			return exitUnavailable
		}
	}
	return exitOK
}

// partsSize is what installing it downloads, with the Node runtime it runs on.
func partsSize(it bundles.Item) int64 {
	var n int64
	for _, p := range bundles.Parts([]bundles.Item{it}) {
		n += p.Bundle.Size
	}
	return n
}

// atTerminal says in is a terminal a person can answer at.
func atTerminal(in io.Reader) bool {
	f, ok := in.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// confirm asks whether to download total bytes, and says so when the answer is no.
func confirm(in io.Reader, out io.Writer, total int64) bool {
	fmt.Fprintf(out, "Download %s? [y/N] ", bundles.SizeText(total))
	line, _ := bufio.NewReader(in).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
		fmt.Fprintln(out, "Nothing was downloaded.")
		return false
	}
	return true
}

// setupChrome installs omni's own Chrome for Testing from Google's bucket at the
// pinned URL, or from a file a person brought, checked the same either way.
func setupChrome(ctx context.Context, in io.Reader, out, errOut io.Writer, c driver.CfT, o setupOptions) int {
	if len(o.archives) > 1 {
		fmt.Fprintf(errOut, "omni: omni setup chrome takes one --archive, %s.\n", c.ArchiveName())
		return exitUsage
	}
	if len(o.archives) == 1 {
		path := o.archives[0]
		f, err := os.Open(path)
		if err != nil {
			fmt.Fprintf(errOut, "omni: %v\n", err)
			return exitUsage
		}
		err = c.InstallArchive(f)
		f.Close()
		if err != nil {
			fmt.Fprintf(errOut, "omni: %s. Nothing was installed from %s.\n", capitalize(err.Error()), path)
			return exitUnavailable
		}
		fmt.Fprintf(out, "Chrome for Testing %s is installed, from %s, and is the one this omni pins.\n", c.Version, path)
		return exitOK
	}
	if _, err := c.Find(); err == nil {
		fmt.Fprintf(out, "Chrome for Testing %s is already installed, and is the one this omni pins.\n", c.Version)
		return exitOK
	}
	url := c.Archive.URL
	if o.base != "" {
		url = o.base + "/" + c.ArchiveName()
	}
	fmt.Fprintf(out, "omni setup chrome downloads Chrome for Testing %s, Google's build of Chrome for automated use, %s, from %s\n",
		c.Version, bundles.SizeText(c.Archive.Size), url)
	fmt.Fprintln(out, "omni runs real websites on this Mac only in it, never in your own Chrome, and never uses your Chrome's Keychain item.")
	if !o.yes {
		if !atTerminal(in) {
			fmt.Fprintln(errOut, "omni: nothing was downloaded. Run this at a terminal to be asked, or with --yes once you've read the above.")
			return exitUsage
		}
		if !confirm(in, out, c.Archive.Size) {
			return exitOK
		}
	}
	if err := bundles.Download(ctx, o.client, url, progressInstaller{c, out, c.Archive.Size}); err != nil {
		if errors.Is(err, bundles.ErrUnreachable) {
			fmt.Fprintf(errOut, "omni: %s. Nothing was installed. On a machine that can reach it, download %s, bring the file here, and run omni setup chrome --archive <file>.\n",
				capitalize(err.Error()), url)
			return exitUnavailable
		}
		fmt.Fprintf(errOut, "omni: %s. Nothing was installed, and nothing is tried again on its own.\n", capitalize(err.Error()))
		return exitUnavailable
	}
	fmt.Fprintf(out, "Chrome for Testing %s is installed, and is the one this omni pins.\n", c.Version)
	return exitOK
}

// chromeStatus says whether Chrome for Testing is installed and unchanged, which hashes
// every file of it, and how old it is once that matters.
func chromeStatus(out io.Writer, c driver.CfT, now time.Time) {
	switch err := c.Verify(); {
	case err == nil:
		fmt.Fprintf(out, "Chrome for Testing %s is installed, in %s, and every file is what omni setup chrome installed.\n", c.Version, c.Dir())
	case errors.Is(err, driver.ErrNoCfT):
		fmt.Fprintf(out, "Chrome for Testing isn't installed. omni setup chrome installs it (%s, from Google's storage). "+
			"For real websites on macOS omni keeps the browser's cookies only in it.\n", bundles.SizeText(c.Archive.Size))
		return
	default:
		fmt.Fprintf(out, "%s.\n", capitalize(err.Error()))
	}
	if old := driver.CfTAgeSentence(driver.CfTAge(now)); old != "" {
		fmt.Fprintln(out, capitalize(old))
	}
}

// progressInstaller says how much of a download has come, a line at each tenth, in
// words the desktop app shows as they are while it installs Chrome for Testing.
type progressInstaller struct {
	bundles.Installer
	out  io.Writer
	size int64
}

func (p progressInstaller) InstallArchive(r io.Reader) error {
	return p.Installer.InstallArchive(&progressReader{r: r, out: p.out, size: p.size})
}

type progressReader struct {
	r      io.Reader
	out    io.Writer
	size   int64
	read   int64
	tenths int64
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.read += int64(n)
	if p.size > 0 {
		if t := min(p.read*10/p.size, 10); t > p.tenths {
			p.tenths = t
			fmt.Fprintf(p.out, "Downloaded %d of %s.\n", (p.read+500_000)/1_000_000, bundles.SizeText(p.size))
		}
	}
	return n, err
}
