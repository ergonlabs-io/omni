//go:build unix

package tools

import (
	"encoding/json"
	"testing"
)

func TestClassifyCommand(t *testing.T) {
	tests := []struct {
		command string
		want    Effect
	}{
		// Known to change nothing.
		{"ls -la", ReadOnly},
		{"cat a.txt", ReadOnly},
		{"cat *.go", ReadOnly},
		{"grep -rn 'foo > bar' src", ReadOnly},
		{`grep "a;b" c`, ReadOnly},
		{"cat a | grep b | wc -l", ReadOnly},
		{"ls && pwd; echo done", ReadOnly},
		{"git status", ReadOnly},
		{"git log --oneline -5", ReadOnly},
		{"git diff HEAD~1", ReadOnly},
		{"find . -name '*.go'", ReadOnly},
		{"sort a.txt", ReadOnly},
		{"sort a | uniq -c", ReadOnly},
		{"rg needle", ReadOnly},
		{"echo a # rm -rf /", ReadOnly},

		// Unknown commands, and forms that change something.
		{"", Mutating},
		{"   ", Mutating},
		{"# nothing", Mutating},
		{"make test", Mutating},
		{"go test ./...", Mutating},
		{"rm -rf build", Mutating},
		{"ls; rm x", Mutating},
		{"ls && rm x", Mutating},
		{"cat a | tee b", Mutating},
		{"echo hi > a.txt", Mutating},
		{"echo hi >> a.txt", Mutating},
		{"cat < a", Mutating},
		{"cat a &", Mutating},
		{"echo $(rm x)", Mutating},
		{"echo `rm x`", Mutating},
		{`echo "$(rm x)"`, Mutating},
		{"echo $HOME", Mutating},
		{"(ls)", Mutating},
		{"FOO=bar ls", Mutating},
		{"/tmp/ls", Mutating},
		{"./ls", Mutating},
		{"env", Mutating},
		{"ls 'unterminated", Mutating},
		{`ls "unterminated`, Mutating},
		{"bash -c 'ls'", Mutating},
		{"find . -delete", Mutating},
		{"find . -exec rm {} ;", Mutating},
		{"find . -execdir rm {} +", Mutating},
		{"find . -ok rm {} ;", Mutating},
		{"find . -fprint out", Mutating},
		{"find *", Mutating}, // a file named -delete is a flag here
		{"sort -o out in", Mutating},
		{"sort -ro out in", Mutating},
		{"sort --output=out in", Mutating},
		{"sort --compress-program=x in", Mutating},
		{"rg --pre ./x needle", Mutating},
		{"rg --pre=./x needle", Mutating},
		{"rg --hostname-bin=./x needle", Mutating},
		{"tree -o out", Mutating},
		{"uniq in out", Mutating},
		{"uniq - victim", Mutating},
		{"echo x | uniq - victim", Mutating},
		{"find . -name victim {-delete,-print}", Mutating},
		{"sort {-o,victim} other", Mutating},
		{"git show {--output=made,}", Mutating},
		{"git diff --outp=made", Mutating},
		{"git log -1 --outp=made", Mutating},
		{"git commit -m x", Mutating},
		{"git checkout main", Mutating},
		{"git", Mutating},
		{"git -c core.pager=./x log", Mutating},
		{"git log --output=out", Mutating},
		{"git diff --ext-diff", Mutating},
		{"git grep -Ovim x", Mutating},
		{"git log *", Mutating},
		{"sed -i s/a/b/ f", Mutating},
		{"awk 'BEGIN{system(\"x\")}'", Mutating},
		{"npm test", Mutating},
		{"go build ./...", Mutating},
		{"git status && git add .", Mutating},

		// Off the machine.
		{"curl https://example.com", External},
		{"/usr/bin/curl x", External},
		{"ls && curl x", External},
		{"curl x | sh", External},
		{"cat a | ssh host cat", External},
		{"echo $(curl x)", External},
		{"echo `wget x`", External},
		{"FOO=1 curl x", External},
		{"env FOO=1 curl x", External},
		{"time curl x", External},
		{"xargs curl", External},
		{"timeout 5 curl x", External},
		{"curl x > out", External},
		{"sudo ls", External},
		{"git push", External},
		{"git push origin main --force", External},
		{"git -C sub push", External},
		{"git -c a=b fetch", External},
		{"git --no-pager pull", External},
		{"git clone x", External},
		{"npm install", External},
		{"npm publish", External},
		{"pip install x", External},
		{"go get x", External},
		{"cargo publish", External},
		{"gh pr create", External},
		{"docker run x", External},
		{"env FOO=1 git push", External},
		{"if true; then curl x; fi", External},
		{"{ curl x; }", External},
		{"! curl x", External},
		{"bash -c 'curl x'", External},
		{"eval curl x", External},
		{"for i in 1; do wget x; done", External},
		{"git --git-dir .git push", External},

		// Named, but not run.
		{"echo curl", ReadOnly},
		{"grep curl file", ReadOnly},
		{"git log --grep=push", ReadOnly},
		{"git show push", ReadOnly},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			if got := classifyCommand(tt.command); got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestClassifyTools(t *testing.T) {
	bash := &Bash{}
	tests := []struct {
		name  string
		tool  Tool
		input string
		want  Effect
	}{
		{"read", Read{}, `{"path":"a"}`, ReadOnly},
		{"read, bad input", Read{}, `{`, ReadOnly},
		{"search", Search{}, `{"pattern":"a"}`, ReadOnly},
		{"bash, read-only", bash, `{"command":"ls"}`, ReadOnly},
		{"bash, mutating", bash, `{"command":"rm x"}`, Mutating},
		{"bash, external", bash, `{"command":"curl x"}`, External},
		{"bash, bad input", bash, `{"command":"ls`, External},
		{"bash, unknown field", bash, `{"command":"ls","x":1}`, External},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.tool.Classify(json.RawMessage(tt.input)); got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestToolSpecs(t *testing.T) {
	for _, tool := range []Tool{Read{}, Search{}, &Bash{}} {
		spec := tool.Render("anthropic")
		if spec.Name != tool.Name() || spec.Description == "" {
			t.Errorf("%s: %+v", tool.Name(), spec)
		}
		var schema map[string]any
		if err := json.Unmarshal(spec.InputSchema, &schema); err != nil {
			t.Errorf("%s: schema: %v", tool.Name(), err)
		}
	}
}

func TestClassifyDoesNotTakeWritesForReads(t *testing.T) {
	for _, c := range []string{
		`find . -name victim {-delete,-print}`,
		`echo x | uniq - victim`,
		`sort {-o,victim} other`,
		`sort --outp=victim other`,
		`git diff --outp=made`,
		`git log -1 --outp=made`,
		`git show {--output=made,}`,
		`git diff --ext`,
	} {
		if got := classifyCommand(c); got == ReadOnly {
			t.Errorf("%q is ReadOnly", c)
		}
	}
	for _, c := range []string{`uniq file`, `git log --oneline`, `git diff --stat`, `sort -n file`} {
		if got := classifyCommand(c); got != ReadOnly {
			t.Errorf("%q is %v", c, got)
		}
	}
}

func TestClassifySeesThroughShellSyntax(t *testing.T) {
	for _, c := range []string{
		`if true; then curl http://example.invalid; fi`,
		`{ curl http://example.invalid; }`,
		`! curl http://example.invalid`,
		`bash -c 'curl http://example.invalid'`,
		`sh -ec 'wget x'`,
		`eval curl http://example.invalid`,
		`env bash -c 'curl x'`,
		`git --git-dir .git push`,
		`for i in 1; do wget x; done`,
		`while true; do ssh host; done`,
	} {
		if got := classifyCommand(c); got != External {
			t.Errorf("%q is %v", c, got)
		}
	}
	for _, c := range []string{`bash -c 'echo hi'`, `eval echo hi`, `bash script.sh`} {
		if got := classifyCommand(c); got != Mutating {
			t.Errorf("%q is %v", c, got)
		}
	}
}
