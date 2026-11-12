package nodebundle

import (
	"strings"
	"testing"
)

// An override may knowingly sit outside one named dependent's range, and only that one.
func TestOverrideOutsideRangeIsNarrow(t *testing.T) {
	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	lock := `{"lockfileVersion":3,"packages":{
	 "":{"dependencies":{"a":"1.0.0","b":"1.0.0"}},
	 "node_modules/a":{"version":"1.0.0","resolved":"https://r/a/-/a-1.0.0.tgz","integrity":"` + integrity + `","license":"MIT","dependencies":{"x":"^1.0.0"}},
	 "node_modules/b":{"version":"1.0.0","resolved":"https://r/b/-/b-1.0.0.tgz","integrity":"` + integrity + `","license":"MIT","dependencies":{"x":"^1.0.0"}},
	 "node_modules/x":{"version":"2.0.0","resolved":"https://r/x/-/x-2.0.0.tgz","integrity":"` + integrity + `","license":"MIT"}}}`
	pkg := `{"dependencies":{"a":"1.0.0","b":"1.0.0"},"overrides":{"x":"2.0.0"}}`
	var p Pins
	p.NPM.Registry = "https://r"
	p.NPM.Packages = map[string]Release{"a": {Version: "1.0.0", License: "MIT"}, "b": {Version: "1.0.0", License: "MIT"}, "x": {Version: "2.0.0", License: "MIT"}}
	p.NPM.Overrides = map[string]Override{"x": {Version: "2.0.0", Reason: "test"}}
	if _, err := CheckLockfile([]byte(lock), []byte(pkg), p); err == nil {
		t.Fatal("accepted an override outside a dependent's range without saying so")
	}
	p.NPM.Overrides = map[string]Override{"x": {Version: "2.0.0", Reason: "test", OutsideRange: []string{"a"}}}
	if _, err := CheckLockfile([]byte(lock), []byte(pkg), p); err == nil {
		t.Fatal("a pass for dependent a also let dependent b through")
	}
	p.NPM.Overrides = map[string]Override{"x": {Version: "2.0.0", Reason: "test", OutsideRange: []string{"a", "b"}}}
	if _, err := CheckLockfile([]byte(lock), []byte(pkg), p); err != nil {
		t.Fatal(err)
	}
}
