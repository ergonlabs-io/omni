package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOlder(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"1.0.0", "1.1.0", true},
		{"1.1.0", "1.0.0", false},
		{"1.0.0", "1.0.0", false},
		{"0.3.0", "1.0.0", true},
		{"1.9.0", "1.10.0", true},
		{"v1.0.0", "1.0.1", true},
		{"1.0.0", "1.0.0-3-gabc1234", true},
		{"1.0.0-3-gabc1234", "1.0.0-12-gdef5678-dirty", true},
		{"1.0.0-3-gabc1234", "1.0.1", true},
		{"1.0.0-rc.1", "1.0.0", true},
		{"1.0.0", "1.0.0-rc.1", false},
		{"dev", "1.0.0", false},
		{"1.0.0", "dev", false},
		{"abc1234", "1.0.0", false},
	} {
		if got := Older(tc.a, tc.b); got != tc.want {
			t.Errorf("Older(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

// fakeManager is a launchctl and systemctl that say they have loaded the definition
// in the file named by loaded, and record what they are asked.
func fakeManager(t *testing.T, loaded string) (calls func() string) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	script := "#!/bin/sh\necho \"$@\" >>'" + log + "'\ncase \"$*\" in\nprint*) printf '\\tpath = %s\\n' '" + loaded +
		"' ;;\n*FragmentPath*) printf 'FragmentPath=%s\\n' '" + loaded + "' ;;\nesac\n"
	for _, name := range []string{"launchctl", "systemctl"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, _ := os.ReadFile(log)
		return string(b)
	}
}

func TestFindAndRemoveService(t *testing.T) {
	for goos, unload := range map[string]string{"darwin": "bootout", "linux": "disable --now"} {
		t.Run(goos, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", "")
			userHome, home := t.TempDir(), t.TempDir()
			// A path that every quoting in either format has to carry back.
			exe := filepath.Join(t.TempDir(), `a "b" & <c> %d $e`)
			if err := os.WriteFile(exe, nil, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, ok := findService(goos, userHome, home); ok {
				t.Fatal("found a service before one was installed")
			}
			wrote, err := Install(goos, userHome, home, exe)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := findService(goos, userHome, t.TempDir()); ok {
				t.Error("another home's service was taken for this one's")
			}
			svc, ok := findService(goos, userHome, home)
			if !ok || svc.Path != wrote.Path || svc.Exe != exe || !svc.Runs(exe) {
				t.Fatalf("%v %+v", ok, svc)
			}

			// A service of the same name from another file is left alone.
			calls := fakeManager(t, "/somewhere/else")
			if svc.Loaded() {
				t.Error("took another file's service for this one")
			}
			calls = fakeManager(t, svc.Path)
			if !svc.Loaded() {
				t.Fatalf("not loaded: %s", calls())
			}
			if err := svc.Start(); err != nil {
				t.Fatal(err)
			}
			if err := svc.Remove(); err != nil {
				t.Fatal(err)
			}
			if got := calls(); !strings.Contains(got, unload) {
				t.Errorf("asked: %s", got)
			}
			if _, err := os.Stat(svc.Path); !os.IsNotExist(err) {
				t.Errorf("still there: %v", err)
			}
		})
	}
}
