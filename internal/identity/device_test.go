package identity

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestADeviceIsNamedOnce(t *testing.T) {
	home := t.TempDir()
	if _, ok, err := DeviceName(home); ok || err != nil {
		t.Fatalf("a new device has a name: %v %v", ok, err)
	}
	if err := SetDeviceName(home, "priya-mac"); err != nil {
		t.Fatal(err)
	}
	if err := SetDeviceName(home, "priya-mac"); err != nil {
		t.Errorf("the same name again: %v", err)
	}
	if err := SetDeviceName(home, "priya-laptop"); !errors.Is(err, ErrDeviceNamed) {
		t.Errorf("a second name: %v", err)
	}
	if got, ok, err := DeviceName(home); got != "priya-mac" || !ok || err != nil {
		t.Errorf("got %q %v %v", got, ok, err)
	}
	left, err := os.ReadDir(home)
	if err != nil || len(left) != 1 {
		t.Errorf("left behind: %v %v", left, err)
	}
}

func TestADeviceNameIsPersonDevice(t *testing.T) {
	for _, name := range []string{"", "mac", "parent", "child", "Priya-Mac", "priya/mac", "-mac", "priya-", "priya--mac", "priya mac", "priya-mac\n", "rotate-key"} {
		if err := CheckDeviceName(name); err == nil {
			t.Errorf("%q passed", name)
		}
	}
	for _, name := range []string{"priya-mac", "vignesh-laptop", "a-b-c", "ops2-box1"} {
		if err := CheckDeviceName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestAnUnreadableNameIsNotNoName(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, deviceFile), []byte("no good\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := DeviceName(home); ok || err == nil {
		t.Errorf("got %v %v", ok, err)
	}
	if err := SetDeviceName(home, "priya-mac"); err == nil {
		t.Error("named over a file nobody could read")
	}
}
