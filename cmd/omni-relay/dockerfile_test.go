package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestTheImageBuildGetsWhatItNeeds reads the Dockerfile and checks that its
// .dockerignore lets in every file the build reads: the sources of each package it
// builds or runs, and each file it copies out of the build context. Without Docker
// a file left out shows only when the image is built, in a release.
func TestTheImageBuildGetsWhatItNeeds(t *testing.T) {
	root := filepath.Join("..", "..")
	b, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	dockerfile := strings.ReplaceAll(string(b), "\\\n", " ")
	patterns := readDockerignore(t, "Dockerfile.dockerignore")

	var need []string
	// The packages the build compiles: `go build ... ./x` and `go run ./x`.
	pkgs := regexp.MustCompile(`(?m)go (?:build|run)\b[^\n]*?\s(\./[\w./-]+)`).FindAllStringSubmatch(dockerfile, -1)
	if len(pkgs) < 2 {
		t.Fatalf("found %d go build or go run lines in the Dockerfile, want both", len(pkgs))
	}
	for _, m := range pkgs {
		need = append(need, moduleFiles(t, root, m[1])...)
	}
	// Files a later stage copies from the build's /src, which is the context.
	for _, m := range regexp.MustCompile(`/src/([\w./-]+)`).FindAllStringSubmatch(dockerfile, -1) {
		need = append(need, m[1])
	}
	need = append(need, "go.mod", "go.sum")

	for _, f := range need {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("the build needs %s: %v", f, err)
		}
		if ignored(patterns, f) {
			t.Errorf("the build needs %s, but the .dockerignore leaves it out", f)
		}
	}
}

// moduleFiles lists, relative to the module root, the Go and embedded files of
// every package of this module that pkg builds from.
func moduleFiles(t *testing.T, root, pkg string) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", "-json=Dir,GoFiles,CgoFiles,EmbedFiles,Module", pkg)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %s: %v", pkg, err)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for dec.More() {
		var p struct {
			Dir                           string
			GoFiles, CgoFiles, EmbedFiles []string
			Module                        *struct{ Main bool }
		}
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		if p.Module == nil || !p.Module.Main {
			continue
		}
		rel, err := filepath.Rel(abs, p.Dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, list := range [][]string{p.GoFiles, p.CgoFiles, p.EmbedFiles} {
			for _, f := range list {
				files = append(files, filepath.ToSlash(filepath.Join(rel, f)))
			}
		}
	}
	if len(files) == 0 {
		t.Fatalf("go list %s found none of this module's files", pkg)
	}
	return files
}

type ignorePattern struct {
	glob   string
	negate bool
}

func readDockerignore(t *testing.T, name string) []ignorePattern {
	t.Helper()
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []ignorePattern
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := ignorePattern{}
		if strings.HasPrefix(line, "!") {
			p.negate, line = true, strings.TrimSpace(line[1:])
		}
		p.glob = strings.TrimSuffix(path.Clean(strings.TrimPrefix(line, "/")), "/")
		out = append(out, p)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// ignored applies the patterns as Docker does: in order, the last one that matches
// the file or a folder above it wins, and ** matches any number of folders.
func ignored(patterns []ignorePattern, file string) bool {
	out := false
	for _, p := range patterns {
		for dir := file; dir != "."; dir = path.Dir(dir) {
			if globMatch(p.glob, dir) {
				out = !p.negate
				break
			}
		}
	}
	return out
}

func globMatch(glob, name string) bool {
	return matchParts(strings.Split(glob, "/"), strings.Split(name, "/"))
}

func matchParts(glob, name []string) bool {
	if len(glob) == 0 {
		return len(name) == 0
	}
	if glob[0] == "**" {
		for i := 0; i <= len(name); i++ {
			if matchParts(glob[1:], name[i:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	ok, err := path.Match(glob[0], name[0])
	return err == nil && ok && matchParts(glob[1:], name[1:])
}

func TestTheDockerignoreMatcher(t *testing.T) {
	patterns := []ignorePattern{{glob: "*"}, {glob: "cmd", negate: true}, {glob: "**/*_test.go"}}
	for file, want := range map[string]bool{
		"LICENSE":                  true,
		"cmd/omni-relay/a.go":      false,
		"cmd/omni-relay/a_test.go": true,
		"a_test.go":                true,
		"scripts/notices/x.go":     true,
	} {
		if got := ignored(patterns, file); got != want {
			t.Errorf("%s: ignored %v, want %v", file, got, want)
		}
	}
}
