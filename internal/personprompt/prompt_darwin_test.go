//go:build darwin && !omni_contract

package personprompt

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The dialog's script compiles, and says yes only when Allow was chosen. It isn't
// run: that would put a real dialog on the screen.
func TestTheDialogScriptCompilesAndDefaultsToNo(t *testing.T) {
	src := fmt.Sprintf(script, 100)
	for _, want := range []string{`defaultButton: "Don't Allow"`, `cancelButton: "Don't Allow"`, `r.buttonReturned === 'Allow'`, `!r.gaveUp`, `fileHandleWithStandardInput`, `return 'no'`} {
		if !strings.Contains(src, want) {
			t.Errorf("the script lacks %s", want)
		}
	}
	if strings.Contains(src, "argv[") {
		t.Errorf("the script reads its question from its command line")
	}
	out, err := exec.Command("/usr/bin/osacompile", "-l", "JavaScript", "-e", src, "-o", filepath.Join(t.TempDir(), "p.scpt")).CombinedOutput()
	if err != nil {
		t.Fatalf("osacompile: %v: %s", err, out)
	}
}
