package docs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// The local OCR models omni looks for are the two DOC-13 named, both
// Apache-2.0: IBM's Granite-Docling-258M, run by the docling command, and
// Baidu's PaddleOCR-VL, run by the paddleocr command. omni never downloads
// either: a person installs one, its command and its weights, and omni uses it
// once both are there. Each runs as one of the session's commands, in its
// sandbox and with no network, offline so it can't fetch weights, on a PNG the
// worker drew, and prints what it read as Markdown.

// ocrTimeout bounds one page's reading.
const ocrTimeout = 3 * time.Minute

// maxOCROutput bounds what one reading prints.
const maxOCROutput = 256 << 10

// commandOCR is an installed model run by its command.
type commandOCR struct {
	name string
	// command is the shell command that reads the picture at %[1]s into
	// Markdown files in the directory at %[2]s, both quoted.
	command string
}

func (c commandOCR) Name() string { return c.name }

func (c commandOCR) Read(ctx context.Context, env tools.Env, picture string) (string, error) {
	if env.Sandbox == nil {
		return "", errors.New("there is no sandbox to run it in")
	}
	out, err := os.MkdirTemp(filepath.Dir(picture), "read-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(out)
	// What it prints along the way is noise: what it read is in the files.
	script := fmt.Sprintf(c.command, shellQuote(picture), shellQuote(out)) + " >/dev/null 2>&1 && cat " + shellQuote(out) + "/*.md " + shellQuote(out) + "/*/*.md 2>/dev/null"
	res, err := tools.RunCheck(ctx, tools.CheckCommand{
		Command: script, Workspace: filepath.Dir(picture), Sandbox: env.Sandbox, Secrets: env.Secrets,
		Timeout: ocrTimeout, MaxOutput: maxOCROutput,
	})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 && strings.TrimSpace(res.Output) == "" {
		return "", fmt.Errorf("it exited %d", res.ExitCode)
	}
	return res.Output, nil
}

// OCRProbe is where DetectOCR looks. Zero fields mean the system's.
type OCRProbe struct {
	// Home is the person's home directory.
	Home string
	// LookPath finds a command.
	LookPath func(string) (string, error)
	// Getenv reads the environment.
	Getenv func(string) string
}

// DetectOCR finds a local OCR model a person installed, Granite-Docling first,
// or nil if there is none. A command with no weights beside it doesn't count:
// it would try to fetch them.
func DetectOCR(p OCRProbe) LocalOCR {
	if p.LookPath == nil {
		p.LookPath = exec.LookPath
	}
	if p.Getenv == nil {
		p.Getenv = os.Getenv
	}
	if p.Home == "" {
		p.Home, _ = os.UserHomeDir()
	}
	if p.Home == "" {
		return nil
	}
	if bin, err := p.LookPath("docling"); err == nil && hasEntries(filepath.Join(hfHub(p), "models--ibm-granite--granite-docling-258M", "snapshots")) {
		return commandOCR{
			name:    "Granite-Docling-258M",
			command: "HF_HUB_OFFLINE=1 " + shellQuote(bin) + " --pipeline vlm --vlm-model granite_docling --to md --output %[2]s %[1]s",
		}
	}
	if bin, err := p.LookPath("paddleocr"); err == nil {
		if m, _ := filepath.Glob(filepath.Join(p.Home, ".paddlex", "official_models", "PaddleOCR-VL*")); len(m) > 0 {
			return commandOCR{
				name:    "PaddleOCR-VL",
				command: shellQuote(bin) + " doc_parser -i %[1]s --save_path %[2]s",
			}
		}
	}
	return nil
}

// hfHub is the Hugging Face cache, where docling keeps its weights.
func hfHub(p OCRProbe) string {
	if d := p.Getenv("HF_HUB_CACHE"); d != "" {
		return d
	}
	if d := p.Getenv("HF_HOME"); d != "" {
		return filepath.Join(d, "hub")
	}
	return filepath.Join(p.Home, ".cache", "huggingface", "hub")
}

func hasEntries(dir string) bool {
	ents, err := os.ReadDir(dir)
	return err == nil && len(ents) > 0
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
