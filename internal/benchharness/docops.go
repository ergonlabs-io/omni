package benchharness

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed docbench
var docbenchFS embed.FS

// DocTask is one task of the document eval: a DocOps task, run from a checkout of
// that benchmark, with the policies that stand in for a model.
type DocTask struct {
	// Key names the task in reports and in docbench/scripts.
	Key string
	// Dir is the task's directory in DocOps's tasks/.
	Dir string
	// File is the one input document, in the task's environment/.
	File string
	// Allow lists features the task asks to change, so the preservation check
	// doesn't count them as damage.
	Allow []string
}

// DocImage is the image every document task's image is built on.
const DocImage = "omni-docbench-base:arm64"

// DocWorkDir is where a document task's files are, and where its session works.
const DocWorkDir = "/work"

// MakeDocTask writes a task in Harbor's layout from a DocOps checkout: its
// instruction and input, its own tests (unchanged), and a test.sh of ours that runs
// them and then the preservation check. DocOps's Docker images and its bundled
// skills are not used: the arms are built on DocImage.
func MakeDocTask(docops string, t DocTask, dest string) (string, error) {
	src := filepath.Join(docops, "tasks", t.Dir)
	dir := filepath.Join(dest, t.Key)
	env := filepath.Join(dir, "environment")
	tests := filepath.Join(dir, "tests")
	for _, d := range []string{env, tests} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return "", err
		}
	}
	copyFile := func(from, to string) error {
		b, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, 0o644)
	}
	// DocOps works in /root. A session can't make a project of a home directory, so
	// the task lives in /work, and the paths its text and tests name move with it.
	moved := func(from, to string) error {
		b, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		return os.WriteFile(to, []byte(strings.ReplaceAll(string(b), "/root", DocWorkDir)), 0o644)
	}
	if err := moved(filepath.Join(src, "instruction.md"), filepath.Join(dir, "instruction.md")); err != nil {
		return "", err
	}
	if err := copyFile(filepath.Join(src, "environment", t.File), filepath.Join(env, t.File)); err != nil {
		return "", err
	}
	_ = copyFile(filepath.Join(src, "environment", "original_task_description.txt"), filepath.Join(env, "original_task_description.txt"))
	dockerfile := fmt.Sprintf("FROM %s\nWORKDIR %s\nCOPY %s %s/%s\nCOPY original_task_description.txt %s/\n", DocImage, DocWorkDir, t.File, DocWorkDir, t.File, DocWorkDir)
	if err := os.WriteFile(filepath.Join(env, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(filepath.Join(src, "tests"))
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.Name() == "test.sh" || e.IsDir() {
			continue
		}
		var err error
		if e.Name() == "task_metadata.json" {
			err = moved(filepath.Join(src, "tests", e.Name()), filepath.Join(tests, e.Name()))
		} else {
			err = copyFile(filepath.Join(src, "tests", e.Name()), filepath.Join(tests, e.Name()))
		}
		if err != nil {
			return "", err
		}
	}
	preserve, err := docbenchFS.ReadFile("docbench/preserve.py")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tests, "preserve.py"), preserve, 0o644); err != nil {
		return "", err
	}
	testSh := fmt.Sprintf(`#!/bin/bash
# DocOps's own tests decide the reward. The preservation check only reports.
set +e
mkdir -p /logs/verifier
cd /tests
pytest /tests/test_outputs.py -p no:cacheprovider -q > /logs/verifier/pytest.txt 2>&1
code=$?
python3 /tests/preserve.py /logs/original/%s %s/submission/%s --allow %q > /logs/verifier/extra.json 2> /logs/verifier/preserve.err
if [ $code -eq 0 ]; then echo 1 > /logs/verifier/reward.txt; else echo 0 > /logs/verifier/reward.txt; fi
exit 0
`, t.File, DocWorkDir, t.File, strings.Join(t.Allow, ","))
	if err := os.WriteFile(filepath.Join(tests, "test.sh"), []byte(testSh), 0o755); err != nil {
		return "", err
	}
	toml := `[metadata]
category = "document-processing"

[verifier]
timeout_sec = 600.0

[agent]
timeout_sec = 900.0

[environment]
cpus = 2
memory_mb = 3072
`
	if err := os.WriteFile(filepath.Join(dir, "task.toml"), []byte(toml), 0o644); err != nil {
		return "", err
	}
	return dir, nil
}

// Policy is what a scripted model does for a task: bash steps in order, and
// the steps it takes if omni's document check tells it something at the follow-up.
type Policy struct {
	Steps, Repair []Step
}

// LoadPolicy reads docbench/scripts/<task>/<persona>: its NN-*.sh files in name
// order are the steps, and repair/NN-*.sh the steps after a document check.
func LoadPolicy(task, persona string) (Policy, error) {
	root := path.Join("docbench", "scripts", task, persona)
	read := func(dir string) ([]Step, error) {
		entries, err := fs.ReadDir(docbenchFS, dir)
		if err != nil {
			return nil, nil
		}
		var names []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".sh") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		var steps []Step
		for _, n := range names {
			b, err := docbenchFS.ReadFile(path.Join(dir, n))
			if err != nil {
				return nil, err
			}
			steps = append(steps, Step{Bash: string(b)})
		}
		return steps, nil
	}
	steps, err := read(root)
	if err != nil {
		return Policy{}, err
	}
	if len(steps) == 0 {
		return Policy{}, fmt.Errorf("benchharness: no script for task %s persona %s", task, persona)
	}
	repair, err := read(path.Join(root, "repair"))
	return Policy{Steps: steps, Repair: repair}, err
}

// DocCatalog is the tasks of the document eval.
var DocCatalog = []DocTask{
	{Key: "word_003", Dir: "atomic__word_003_client_letter_editing_seed", File: "word_003_client_letter_editing_seed.docx"},
	{Key: "word_006", Dir: "atomic__word_006_section_reorder_seed", File: "word_006_section_reorder_seed.docx"},
	{Key: "excel_001", Dir: "atomic__excel_001_budget_bucket_totals_seed", File: "excel_001_budget_bucket_totals_seed.xlsx", Allow: []string{"formulas"}},
	{Key: "ppt_004", Dir: "atomic__ppt_004_slide_reorder_seed", File: "ppt_004_slide_reorder_seed.pptx"},
	{Key: "ppt_006", Dir: "atomic__ppt_006_delete_outdated_slide_seed", File: "ppt_006_delete_outdated_slide_seed.pptx", Allow: []string{"slides", "shapes", "text bodies"}},
}
