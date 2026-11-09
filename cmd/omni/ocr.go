package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"golang.org/x/term"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/docs"
)

const ocrHelp = `omni ocr — the OCR model that reads scanned PDF pages on this machine

USAGE
    omni ocr [status]
    omni ocr fetch [--yes]

omni reads a PDF's own text. A scanned page has none, so by default omni doc look
shows a picture of it to the session's model, once you say yes, and the picture
leaves this machine. With native.local_ocr = true in omni.conf's [native], an OCR
model reads such pages here instead: TeleOCR (Apache-2.0), about 1.3 GB, run by a
llama-server you install. It reads one page at a time, loads when a page needs
it and unloads after a minute. It runs on the CPU, about a minute a page, as its
sandbox keeps it from the GPU. On a Mac, native.local_ocr_gpu = true lets it use
the GPU through Metal, about 15 s a page, by letting it reach the GPU's driver
and Apple's shader compiler, which runs outside the sandbox.

status says whether local OCR is on, whether the model's files are here and are
the ones omni pins, and whether your llama-server loads the model. Loading it is
the check: stock llama.cpp can't load TeleOCR yet, and needs the four changes to
src/models/qwen2vl.cpp in the PATCHES.md of huggingface.co/nandraj/NaviDC-OCR-GGUF.

fetch says what it downloads, from where and how much, and asks before fetching
anything. Each file is kept only if its SHA-256 is the one omni pins. Files that
are already here and match aren't fetched again.

omni uses the llama-server on your PATH, or a link to one at
~/.omni/models/teleocr/llama-server, which wins.

FLAGS
    --yes    fetch without asking, having read what it downloads
`

func runOCR(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Fprint(os.Stdout, ocrHelp)
		return exitOK
	}
	home, err := config.Home()
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	on, gpu := false, false
	if eff, err := loadHere(""); err == nil {
		on, gpu = eff.NativeLocalOCR.V, eff.NativeLocalOCRGPU.V
	} else {
		errorf("%v", err)
		return exitConfig
	}
	probe := docs.OCRProbe{OmniHome: home, GPU: gpu}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch {
	case len(args) == 0 || args[0] == "status":
		return ocrStatus(ctx, os.Stdout, probe, on)
	case args[0] == "fetch":
		yes := false
		for _, a := range args[1:] {
			if a != "--yes" {
				errorf("ocr fetch: unknown argument %q", a)
				return exitUsage
			}
			yes = true
		}
		return ocrFetch(ctx, os.Stdin, os.Stdout, os.Stderr, probe, on, yes, docs.FetchOptions{Progress: os.Stderr})
	}
	errorf("ocr: unknown subcommand %q: use status or fetch", args[0])
	return exitUsage
}

func ocrStatus(ctx context.Context, out io.Writer, probe docs.OCRProbe, on bool) int {
	dir := docs.OCRModelDir(probe.OmniHome)
	if on {
		fmt.Fprintln(out, "Local OCR is on (native.local_ocr in omni.conf).")
		if probe.GPU {
			fmt.Fprintln(out, "It may use the GPU (native.local_ocr_gpu in omni.conf): its sandbox lets it reach the GPU's driver and Apple's shader compiler.")
		} else {
			fmt.Fprintln(out, "It runs on the CPU. On a Mac, native.local_ocr_gpu = true in omni.conf's [native] lets it use the GPU, about four times as fast.")
		}
	} else {
		fmt.Fprintln(out, "Local OCR is off: scanned pages go to the session's model as pictures, once you say yes. Set native.local_ocr = true in omni.conf's [native] to have them read here.")
	}
	missing := docs.TeleOCR.Missing(dir)
	if len(missing) == 0 {
		fmt.Fprintf(out, "%s's files are in %s, and are the ones omni pins.\n", docs.TeleOCR.Name, dir)
	} else {
		fmt.Fprintf(out, "%s's files aren't here, or haven't been checked: %s. omni ocr fetch says what it downloads and asks first.\n", docs.TeleOCR.Name, strings.Join(missing, ", "))
	}
	bin, err := probe.FindServer()
	if err != nil {
		fmt.Fprintf(out, "%s.\n", capitalize(err.Error()))
		return exitOK
	}
	fmt.Fprintf(out, "llama-server: %s\n", bin)
	if len(missing) > 0 {
		return exitOK
	}
	fmt.Fprintf(out, "Loading %s to check that this llama-server runs it…\n", docs.TeleOCR.Name)
	err = docs.ProbeOCR(ctx, probe)
	docs.StopOCR(probe)
	if err != nil {
		fmt.Fprintf(out, "It can't: %s\n", err)
		return exitOK
	}
	fmt.Fprintf(out, "It loads, in a sandbox with no network, so omni doc look can read scanned pages here.\n")
	return exitOK
}

func ocrFetch(ctx context.Context, in io.Reader, out, errOut io.Writer, probe docs.OCRProbe, on, yes bool, o docs.FetchOptions) int {
	if !on {
		fmt.Fprintln(errOut, "omni: local OCR is off. Set native.local_ocr = true in omni.conf's [native] first: then omni ocr fetch fetches the model it uses.")
		return exitConfig
	}
	dir := docs.OCRModelDir(probe.OmniHome)
	m := docs.TeleOCR
	if len(m.Missing(dir)) == 0 {
		fmt.Fprintf(out, "%s's files are already here, and are the ones omni pins.\n", m.Name)
		return exitOK
	}
	fmt.Fprintf(out, "omni ocr fetch downloads %s", m.Describe(dir))
	if !yes {
		f, ok := in.(*os.File)
		if !ok || !term.IsTerminal(int(f.Fd())) {
			fmt.Fprintln(errOut, "omni: nothing was fetched. Run this at a terminal to be asked, or with --yes once you've read the above.")
			return exitUsage
		}
		fmt.Fprintf(out, "Download %s? [y/N] ", sizeText(m.Size()))
		line, _ := bufio.NewReader(in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Fprintln(out, "Nothing was fetched.")
			return exitOK
		}
	}
	if err := m.Fetch(ctx, dir, o); err != nil {
		fmt.Fprintf(errOut, "omni: %v. What didn't match was not kept.\n", err)
		return exitUnavailable
	}
	fmt.Fprintf(out, "%s is here, and its files are the ones omni pins. omni ocr status checks that your llama-server loads it.\n", m.Name)
	return exitOK
}

func sizeText(n int64) string { return fmt.Sprintf("%.2f GB", float64(n)/1e9) }

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
