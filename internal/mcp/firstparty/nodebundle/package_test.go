package nodebundle

import "testing"

func TestTarballPlatformAndInstallScripts(t *testing.T) {
	l := Locked{Name: "@napi-rs/canvas-linux-x64-gnu", Version: "0.1.100", License: "MIT", OS: []string{"linux"}, CPU: []string{"x64"}, Optional: true}
	good := `{"name":"@napi-rs/canvas-linux-x64-gnu","version":"0.1.100","license":"MIT","os":["linux"],"cpu":["x64"]}`
	if err := CheckPackageJSON([]byte(good), l, Pins{}); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{`,"scripts":{"install":"native-installer"}`, `,"scripts":{"postinstall":""}`, `,"scripts":{"preinstall":"x"}`, `,"os":["darwin"]`, `,"cpu":["arm64"]`} {
		data := good[:len(good)-1] + extra + "}"
		if err := CheckPackageJSON([]byte(data), l, Pins{}); err == nil {
			t.Errorf("accepted %s", extra)
		}
	}
}
