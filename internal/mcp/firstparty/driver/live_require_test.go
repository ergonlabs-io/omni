package driver_test

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// livePrerequisiteMissing preserves the reason while making missing prerequisites
// fatal when a gate requires the live browser tests.
func livePrerequisiteMissing(t *testing.T, reason any) {
	t.Helper()
	if os.Getenv("OMNI_REQUIRE_BUNDLES") == "1" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// Use the test binary to check real testing.T skip/failure behavior without Chrome.
func TestLivePrerequisiteHelper(t *testing.T) {
	const child = "OMNI_TEST_LIVE_PREREQUISITE_HELPER"
	const reason = "live prerequisite unavailable"
	if os.Getenv(child) == "1" {
		livePrerequisiteMissing(t, errors.New(reason))
		t.Fatal("missing prerequisite returned")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, require := range []string{"", "0", "1"} {
		t.Run("require="+require, func(t *testing.T) {
			t.Setenv(child, "1")
			t.Setenv("OMNI_REQUIRE_BUNDLES", require)
			cmd := exec.Command(exe, "-test.run=^TestLivePrerequisiteHelper$", "-test.v")
			out, err := cmd.CombinedOutput()
			want := "--- SKIP: TestLivePrerequisiteHelper"
			if require == "1" {
				want = "--- FAIL: TestLivePrerequisiteHelper"
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 {
					t.Fatalf("required prerequisite: err=%v\n%s", err, out)
				}
			} else if err != nil {
				t.Fatalf("optional prerequisite: err=%v\n%s", err, out)
			}
			if !strings.Contains(string(out), want) || !strings.Contains(string(out), reason) || strings.Contains(string(out), "missing prerequisite returned") {
				t.Fatalf("want %q and original reason:\n%s", want, out)
			}
		})
	}
}
