package appsig

import (
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

// These hand Judge processes as the kernel would describe them, and a verifier that
// stands in for the code signing tool. No test here reads a real signature.

const (
	team   = "ABCDE12345"
	bundle = "/Applications/omni.app"
	cdhash = "6f3814fa119eb92ea149506ca2a6c62b8ff8097b"
)

var want = Want{Team: team, Version: "1.2.0", Bundle: bundle, Home: "/Users/p", TempDir: "/var/folders/x/T/"}

// theApp is the app as the system starts it.
func theApp() Process {
	return Process{
		Flags:  csValid | csHard | csKill | csRuntime | 0x20000000,
		CDHash: cdhash,
		Team:   team,
		Path:   bundle + "/Contents/MacOS/omni",
		Args:   []string{bundle + "/Contents/MacOS/omni"},
		Env:    []string{"HOME=/Users/p", "TMPDIR=/var/folders/x/T/", "PATH=/usr/bin:/bin", "USER=p", "XPC_SERVICE_NAME=application.io.ergonlabs.omni.desktop", "LC_CTYPE=UTF-8"},
	}
}

// signs says yes to exactly the requirement for the app at bundle with cdhash.
func signs(t *testing.T) Verifier {
	return func(b, req string) (bool, error) {
		if b != bundle {
			t.Errorf("verified %q", b)
		}
		return req == Requirement(want, cdhash), nil
	}
}

func TestTheAppAsTheSystemStartsItIsTheApp(t *testing.T) {
	if err := Judge(theApp(), want, signs(t)); err != nil {
		t.Fatal(err)
	}
	// An old Launch Services' process serial number is no switch.
	p := theApp()
	p.Args = append(p.Args, "-psn_0_12345")
	if err := Judge(p, want, signs(t)); err != nil {
		t.Fatal(err)
	}
}

func TestAnythingElseIsNotTheApp(t *testing.T) {
	cases := map[string]func(p *Process, w *Want){
		"an unsigned daemon":       func(_ *Process, w *Want) { w.Team = "" },
		"a dev daemon":             func(_ *Process, w *Want) { w.Version = "dev" },
		"a daemon not in an app":   func(_ *Process, w *Want) { w.Bundle = "" },
		"invalid code":             func(p *Process, _ *Want) { p.Flags &^= csValid },
		"no hardened runtime":      func(p *Process, _ *Want) { p.Flags &^= csRuntime },
		"not killed on a bad page": func(p *Process, _ *Want) { p.Flags &^= csKill },
		"a debugger may attach":    func(p *Process, _ *Want) { p.Flags |= csGetTaskAllow },
		"a debugger attached":      func(p *Process, _ *Want) { p.Flags |= csDebugged },
		"no cdhash":                func(p *Process, _ *Want) { p.CDHash = "" },
		"another team":             func(p *Process, _ *Want) { p.Team = "ZZZZZ99999" },
		"remote debugging":         func(p *Process, _ *Want) { p.Args = append(p.Args, "--remote-debugging-port=9222") },
		"an inspector":             func(p *Process, _ *Want) { p.Args = append(p.Args, "--inspect=9229") },
		"a renderer wrapper":       func(p *Process, _ *Want) { p.Args = append(p.Args, "--renderer-cmd-prefix=/tmp/x") },
		"any argument at all":      func(p *Process, _ *Want) { p.Args = append(p.Args, "file.txt") },
		"no command line":          func(p *Process, _ *Want) { p.Args = nil },
		"run as node":              func(p *Process, _ *Want) { p.Env = append(p.Env, "ELECTRON_RUN_AS_NODE=1") },
		"node options":             func(p *Process, _ *Want) { p.Env = append(p.Env, "NODE_OPTIONS=--require /tmp/x.js") },
		"an injected library":      func(p *Process, _ *Want) { p.Env = append(p.Env, "DYLD_INSERT_LIBRARIES=/tmp/x.dylib") },
		"another omni home":        func(p *Process, _ *Want) { p.Env = append(p.Env, "OMNI_HOME=/tmp/fake") },
		"a node IPC channel":       func(p *Process, _ *Want) { p.Env = append(p.Env, "NODE_CHANNEL_FD=3") },
		"another home":             func(p *Process, _ *Want) { p.Env[0] = "HOME=/tmp/fake" },
		"no home":                  func(p *Process, _ *Want) { p.Env = p.Env[1:] },
		"home set twice":           func(p *Process, _ *Want) { p.Env = append(p.Env, "HOME=/Users/p") },
		"another temporary folder": func(p *Process, _ *Want) { p.Env[1] = "TMPDIR=/tmp/fake/" },
		"a socket for its stderr":  func(p *Process, _ *Want) { p.InheritableSockets = []int{2} },
		"an inherited socket":      func(p *Process, _ *Want) { p.InheritableSockets = []int{7} },
		"a copy elsewhere":         func(p *Process, _ *Want) { p.Path = "/tmp/omni.app/Contents/MacOS/omni" },
		"a helper inside": func(p *Process, _ *Want) {
			p.Path = bundle + "/Contents/Frameworks/omni Helper.app/Contents/MacOS/omni Helper"
		},
		// omni Browser, the copy of the app's stub the daemon's browser runs pages in, sits
		// beside the app's binary, so its path names this bundle. Its signature is its own,
		// so its cdhash is never the bundle's main executable's, and the requirement fails
		// even if a page that broke it rewrote its own argv and environment to look plain.
		"omni Browser, scrubbed": func(p *Process, _ *Want) {
			p.Path = bundle + "/Contents/MacOS/omni Browser"
			p.Args = []string{p.Path}
			p.CDHash = "0b4e5f6a7c8d9e0f1a2b3c4d5e6f708192a3b4c5"
		},
		"omni Browser, as the driver starts it": func(p *Process, _ *Want) {
			p.Path = bundle + "/Contents/MacOS/omni Browser"
			p.Args = []string{p.Path, "--omni-browser-host", "--user-data-dir=/Users/p/.omni/browser/x", "--remote-debugging-pipe"}
			p.CDHash = "0b4e5f6a7c8d9e0f1a2b3c4d5e6f708192a3b4c5"
		},
		"a binary not in an app":       func(p *Process, _ *Want) { p.Path = "/usr/local/bin/omni" },
		"a signature the tool refuses": func(p *Process, _ *Want) { p.CDHash = strings.Repeat("0", 40) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			p, w := theApp(), want
			p.Env = append([]string(nil), p.Env...)
			change(&p, &w)
			err := Judge(p, w, func(b, req string) (bool, error) { return req == Requirement(want, cdhash) && b == bundle, nil })
			if !errors.Is(err, ErrNotTheApp) {
				t.Fatalf("got %v", err)
			}
		})
	}
	// The tool failing is a no, not a yes.
	if err := Judge(theApp(), want, func(string, string) (bool, error) { return false, errors.New("timed out") }); !errors.Is(err, ErrNotTheApp) {
		t.Fatalf("got %v", err)
	}
}

// The requirement pins Apple's Developer ID chain, the team, the bundle, the version,
// the code that runs, and the entitlements that would let another program in.
func TestTheRequirementPinsEverything(t *testing.T) {
	req := Requirement(want, cdhash)
	for _, part := range []string{
		`anchor apple generic`,
		`certificate 1[field.1.2.840.113635.100.6.2.6] exists`,
		`certificate leaf[field.1.2.840.113635.100.6.1.13] exists`,
		`certificate leaf[subject.OU] = "ABCDE12345"`,
		`identifier "io.ergonlabs.omni.desktop"`,
		`info["CFBundleShortVersionString"] = "1.2.0"`,
		`cdhash H"` + cdhash + `"`,
		`!(entitlement["com.apple.security.get-task-allow"] exists)`,
		`!(entitlement["com.apple.security.cs.disable-library-validation"] exists)`,
		`!(entitlement["com.apple.security.cs.allow-dyld-environment-variables"] exists)`,
	} {
		if !strings.Contains(req, part) {
			t.Errorf("no %s in\n%s", part, req)
		}
	}
	if strings.Count(req, " and ") != 6+len(Forbidden) {
		t.Errorf("the conditions aren't all joined by and: %s", req)
	}
}

func TestTheDaemonsBundle(t *testing.T) {
	for exe, want := range map[string]string{
		"/Applications/omni.app/Contents/Resources/bin/omni":        "/Applications/omni.app",
		"/Users/p/Applications/o m.app/Contents/Resources/bin/omni": "/Users/p/Applications/o m.app",
		"/opt/homebrew/bin/omni":                                    "",
		"/Applications/omni.app/Contents/MacOS/omni":                "",
		`/x/"q".app/Contents/Resources/bin/omni`:                    "",
	} {
		if got := BundleOfDaemon(exe); got != want {
			t.Errorf("%s: got %q", exe, got)
		}
	}
}

func TestTheAppsBrowser(t *testing.T) {
	if got := BrowserHostOf("/Applications/omni.app/Contents/Resources/bin/omni"); got != "/Applications/omni.app/Contents/MacOS/omni Browser" {
		t.Errorf("got %q", got)
	}
	if got := BrowserHostOf("/opt/homebrew/bin/omni"); got != "" {
		t.Errorf("a daemon not in the app has no app browser, got %q", got)
	}
}

func TestProcArgs(t *testing.T) {
	raw := binary.NativeEndian.AppendUint32(nil, 2)
	raw = append(raw, "/A.app/Contents/MacOS/A\x00\x00\x00\x00/A.app/Contents/MacOS/A\x00-psn_0_1\x00HOME=/Users/p\x00PATH=/bin\x00\x00\x00junk"...)
	args, env, err := procArgs(raw)
	if err != nil || strings.Join(args, "|") != "/A.app/Contents/MacOS/A|-psn_0_1" || strings.Join(env, "|") != "HOME=/Users/p|PATH=/bin" {
		t.Fatalf("args %q env %q err %v", args, env, err)
	}
	for _, bad := range [][]byte{nil, {1, 0}, binary.NativeEndian.AppendUint32(nil, 3), append(binary.NativeEndian.AppendUint32(nil, 3), "/x\x00a\x00"...)} {
		if _, _, err := procArgs(bad); err == nil {
			t.Errorf("read %q", bad)
		}
	}
}
