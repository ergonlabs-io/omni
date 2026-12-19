//go:build unix

package sandbox

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func testPlan() *plan {
	return &plan{
		read:     []string{"/tools", "/home/u/tools"},
		folders:  []access{{"/work", true}, {"/work/ro", false}},
		scratch:  "/scratch",
		hidden:   []string{"/home/u/tools/.ssh"},
		locked:   []string{"/work/.git/hooks"},
		unlocked: []string{"/work/.claude/worktrees"},
		anchors:  []string{"/work/.git"},
		gitDirs:  []string{"/work/.git"},
	}
}

// The one allow past the floor's locks can only unlink, only in a worktree's
// entry, and has to come before an anchor can stop it.
func TestWorktreeEntriesAllowUnlinkingAlone(t *testing.T) {
	t.Parallel()
	p := testPlan()
	p.gitDirs = []string{"/work/.git", "/work/ro/.git", "/work/mixed/.git", "/work/sub/.git"}
	p.gitKids = []string{
		"/work/.git/worktrees/w", "/work/.git/worktrees/v", "/work/ro/.git/worktrees/x",
		"/work/mixed/.git/worktrees/a", "/work/mixed/.git/worktrees/b", "/work/sub/.git/modules/y",
	}
	p.locked = append(p.locked, "/work/mixed/.git/worktrees/b")
	profile, params := renderSeatbelt(p)
	var allowed []string
	for _, param := range params {
		if rest, ok := strings.CutPrefix(param, "-DGITWT_"); ok {
			allowed = append(allowed, rest[strings.Index(rest, "=")+1:])
		}
	}
	if !slices.Equal(allowed, []string{"/work/.git"}) {
		t.Errorf("unlinking is allowed in %v", allowed)
	}
	allow := strings.Index(profile, `(allow file-write-unlink`)
	if allow < 0 || allow < strings.Index(profile, `(param "GITKID_0")`) || allow > strings.Index(profile, `(deny file-write-unlink`) {
		t.Errorf("allow in the wrong place:\n%s", profile)
	}
	if strings.Count(profile, "(allow file-write-unlink") != 1 {
		t.Errorf("more than one allow:\n%s", profile)
	}
}

// Each of these rules closed a real hole, so each is pinned here as well as
// being attacked in the escape tests.
func TestSeatbeltBaseProfile(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		"(deny default)",
		"(allow signal (target same-sandbox))",
		"(allow process-info* (target same-sandbox))",
	} {
		if !strings.Contains(seatbeltBase, want) {
			t.Errorf("base profile lost %s", want)
		}
	}
	for _, banned := range []string{"(allow default)", "(allow file-write* (subpath \"/\"))", "(allow network", "(allow mach-lookup)", "(allow file-read*)"} {
		if strings.Contains(seatbeltBase, banned) {
			t.Errorf("base profile has %s", banned)
		}
	}
	for _, want := range []string{`(deny mach-lookup (xpc-service-name-prefix ""))`, "(deny system-fcntl (fcntl-command 80 110))"} {
		if !strings.Contains(seatbeltFloor, want) {
			t.Errorf("floor lost %s", want)
		}
	}
	if !strings.Contains(seatbeltNetwork, "(remote ip)") || strings.Contains(seatbeltNetwork, "(allow network*)") {
		t.Error("network must stay IP only, or a grant opens Unix sockets")
	}
}

func TestSeatbeltOrderIsThePolicy(t *testing.T) {
	t.Parallel()
	p := testPlan()
	p.locked = append(p.locked, "/work/.claude")
	profile, params := renderSeatbelt(p)
	at := func(s string) int {
		t.Helper()
		i := strings.Index(profile, s)
		if i < 0 {
			t.Fatalf("no %q in:\n%s", s, profile)
		}
		return i
	}
	order := []string{
		"(deny default)",
		`(allow file-read* (subpath (param "READ_0")))`,
		`(allow file-write* (subpath (param "FOLDER_0")))`,
		`(deny file-write* (subpath (param "FOLDER_1")))`,
		`(deny mach-lookup (xpc-service-name-prefix ""))`,
		`(deny file-write* (literal (param "LOCK_0")) (subpath (param "LOCK_0")))`,
		`(deny file-write* (literal (param "LOCK_1")) (require-all (subpath (param "LOCK_1")) (require-not (subpath (param "UNLOCK_0")))))`,
		`(deny file-write* (require-all (regex #"`,
		`(deny file-write-unlink (literal (param "ANCHOR_0")))`,
		`(deny file-read* file-write* file-map-executable process-exec (literal (param "HIDE_0")) (subpath (param "HIDE_0")))`,
	}
	for i := 1; i < len(order); i++ {
		if at(order[i-1]) >= at(order[i]) {
			t.Errorf("%s must come before %s", order[i-1], order[i])
		}
	}
	// An allow past the folders would reopen a read-only folder under it.
	if strings.LastIndex(profile, "(allow file-write*") > at(`(deny mach-lookup (xpc-service-name-prefix ""))`) {
		t.Errorf("writing allowed after the folders:\n%s", profile)
	}
	if strings.Contains(profile, "network-outbound") {
		t.Error("network rules with no grant")
	}
	if !slices.Contains(params, "-DHIDE_0=/home/u/tools/.ssh") || !slices.Contains(params, "-DFOLDER_1=/work/ro") {
		t.Errorf("params %v", params)
	}
}

// The GPU is the OCR server's alone, by its own grant: without it the floor shuts
// every XPC service and no GPU driver opens; with it, the shader compiler and
// the driver's two clients, after the floor so that the floor doesn't shut them
// again, and nothing else.
func TestSeatbeltGPUOnlyWithItsGrant(t *testing.T) {
	t.Parallel()
	gpuRules := []string{
		`(allow iokit-open (iokit-user-client-class "AGXDeviceUserClient" "IOSurfaceRootUserClient"))`,
		`(allow mach-lookup (xpc-service-name "com.apple.MTLCompilerService"))`,
	}
	p := testPlan()
	profile, _ := renderSeatbelt(p)
	for _, r := range gpuRules {
		if strings.Contains(profile, r) {
			t.Errorf("%s with no grant", r)
		}
	}
	if strings.Contains(profile, "iokit-open") {
		t.Error("an IOKit client with no grant")
	}
	before := strings.Count(profile, "(allow mach-lookup")
	p.gpu = true
	profile, _ = renderSeatbelt(p)
	floor := strings.Index(profile, `(deny mach-lookup (xpc-service-name-prefix ""))`)
	for _, r := range gpuRules {
		if i := strings.Index(profile, r); i < floor {
			t.Errorf("%s missing or before the floor", r)
		}
	}
	if n := strings.Count(profile, "(allow mach-lookup"); n != before+1 {
		t.Errorf("%d mach-lookup allows, from %d", n, before)
	}
	if strings.Contains(profile, "xpc-service-name-prefix \"com.apple") {
		t.Error("a prefix of services, not the one")
	}
}

func TestSeatbeltNetworkComesBeforeTheFloor(t *testing.T) {
	t.Parallel()
	p := testPlan()
	p.network = true
	profile, _ := renderSeatbelt(p)
	if strings.Index(profile, "(allow network-outbound (remote ip))") > strings.Index(profile, "(deny mach-lookup (xpc") {
		t.Error("the floor must follow the network rules, or a grant reopens XPC")
	}
}

// A path is data. Whatever it holds, it stays out of the profile's text.
func TestSeatbeltPathsCantInjectRules(t *testing.T) {
	t.Parallel()
	p := testPlan()
	evil := `/work/x")) (allow default) ;`
	p.folders = append(p.folders, access{evil, true})
	p.hidden = append(p.hidden, evil)
	profile, params := renderSeatbelt(p)
	if strings.Contains(profile, "(allow default)") {
		t.Errorf("injected:\n%s", profile)
	}
	if !slices.ContainsFunc(params, func(s string) bool { return strings.HasSuffix(s, evil) }) {
		t.Errorf("path lost: %v", params)
	}
}

func TestSeatbeltUsesAnAbsolutePath(t *testing.T) {
	t.Parallel()
	argv, _, err := seatbelt{}.wrap(nil, testPlan(), []string{"/bin/sh", "-c", "x"}, "/work")
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != "/usr/bin/sandbox-exec" {
		t.Errorf("argv[0] %q", argv[0])
	}
	i := slices.Index(argv, "--")
	if i < 0 || !slices.Equal(argv[i+1:], []string{"/bin/sh", "-c", "x"}) {
		t.Errorf("argv %q", argv)
	}
}

func TestBubblewrapBaseProfile(t *testing.T) {
	t.Parallel()
	args, _, _ := bubblewrapArgs(testPlan(), "/work", holdNothing)
	joined := " " + strings.Join(args, " ") + " "
	for _, want := range []string{"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-net", "--die-with-parent", "--cap-drop ALL", "--chdir /work"} {
		if !strings.Contains(joined, " "+want+" ") {
			t.Errorf("no %s", want)
		}
	}
	// See the profile's comment: this flag would break the kill.
	if strings.Contains(joined, " --new-session ") {
		t.Error("--new-session takes the command out of its process group")
	}
	if strings.Contains(joined, "--bind / /") {
		t.Error("the root must start empty")
	}
}

func TestBubblewrapNetworkFlag(t *testing.T) {
	t.Parallel()
	p := testPlan()
	p.network = true
	args, _, _ := bubblewrapArgs(p, "/work", holdNothing)
	if slices.Contains(args, "--unshare-net") {
		t.Error("network granted but unshared")
	}
}

func TestBubblewrapLeavesLinksInPlace(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	mounted, target := mkdir(t, filepath.Join(root, "mounted")), mkdir(t, filepath.Join(root, "target"))
	symlink := func(path string) string {
		t.Helper()
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	inTree, inRoot := symlink(filepath.Join(mounted, "link")), symlink(filepath.Join(target, "link"))
	alone := symlink(filepath.Join(root, "alone"))
	scratch := mkdir(t, filepath.Join(root, "scratch"))

	for _, tc := range []struct {
		name          string
		folders       []access
		mounted, kept []string
	}{
		{"short list", nil, []string{target, alone}, []string{inTree, inRoot}},
		{"full", []access{{"/", true}}, []string{target}, []string{inTree, inRoot, alone}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &plan{
				system:  []string{mounted},
				read:    []string{target, inRoot, inTree, alone},
				folders: tc.folders,
				scratch: scratch,
			}
			args, _, err := bubblewrapArgs(p, root, holdNothing)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for i, a := range args {
				if a == "--ro-bind-try" && strings.HasPrefix(args[i+1], root) {
					got = append(got, args[i+1])
				}
			}
			// What a link leads to stays read-only even when the link needs no mount.
			if !slices.Equal(got, tc.mounted) {
				t.Errorf("mounted %q, want %q", got, tc.mounted)
			}
			for _, path := range tc.kept {
				if slices.Contains(args, path) {
					t.Errorf("mount on the link %s: %q", path, args)
				}
			}
		})
	}
}

func TestBubblewrapOrderIsThePolicy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mk := func(rel string) string { return mkdir(t, filepath.Join(root, rel)) }
	work, ro := mk("work"), mk("work/ro")
	hook, ssh := mk("work/.git/hooks"), mk("work/ssh")
	file := filepath.Join(work, "netrc")
	write(t, file, "x")
	p := &plan{
		folders: []access{{work, true}, {ro, false}},
		scratch: mk("scratch"),
		hidden:  []string{ssh, file, filepath.Join(root, "unrelated")},
		locked:  []string{hook},
	}
	args, held, err := bubblewrapArgs(p, work, holdMissing)
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 0 {
		t.Errorf("held %v", held)
	}
	pos := func(flag, path string) int {
		t.Helper()
		for i := 0; i+2 < len(args); i++ {
			if args[i] == flag && args[i+1] == path {
				return i
			}
		}
		t.Fatalf("no %s %s in %q", flag, path, args)
		return -1
	}
	seq := []int{pos("--bind", work), pos("--ro-bind", ro), pos("--ro-bind", hook), pos("--tmpfs", ssh)}
	if !slices.IsSorted(seq) {
		t.Errorf("order %v in %q", seq, args)
	}
	for i, a := range args {
		if a == "--ro-bind" && args[i+1] == "/dev/null" && args[i+2] == file {
			return
		}
	}
	t.Errorf("hidden file isn't masked: %q", args)
}

// An unlock only lifts a lock. Whether the path can be written is the folders'
// to say, at the unlock and around it.
func TestBubblewrapUnlockLeavesAccessToTheFolders(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	work := mkdir(t, filepath.Join(root, "work"))
	claude := mkdir(t, filepath.Join(work, ".claude"))
	worktrees := mkdir(t, filepath.Join(claude, "worktrees"))
	for _, tt := range []struct {
		name    string
		folders []access
		want    string
	}{
		{"no folder of its own", []access{{work, true}}, "--bind"},
		{"read-write folder there", []access{{work, true}, {worktrees, true}}, "--bind"},
		{"read-only folder there", []access{{work, true}, {worktrees, false}}, "--ro-bind"},
		{"read-only folder around it", []access{{work, true}, {claude, false}}, ""},
		{"read-write inside read-only", []access{{work, true}, {claude, false}, {worktrees, true}}, "--bind"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := &plan{
				folders:  tt.folders,
				scratch:  mkdir(t, filepath.Join(root, "scratch")),
				locked:   []string{claude},
				unlocked: []string{worktrees},
			}
			args, _, err := bubblewrapArgs(p, work, holdMissing)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for i := 0; i+2 < len(args); i++ {
				if args[i+1] == worktrees && args[i+2] == worktrees {
					got = append(got, args[i])
				}
			}
			switch {
			case tt.want == "" && len(got) != 0:
				t.Errorf("mounted with %q in %q", got, args)
			case tt.want != "" && !slices.Equal(got, []string{tt.want}):
				t.Errorf("mounted with %q, want %s, in %q", got, tt.want, args)
			}
		})
	}
}

func TestMissingLocksGetAPlaceholder(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	s := &Sandbox{placeholders: map[string]int{}}
	dir := lockedName{filepath.Join(root, ".codex"), true}
	file := lockedName{filepath.Join(root, ".mcp.json"), false}
	for _, l := range []lockedName{dir, file} {
		for range 2 {
			if ok, err := s.placeholder(l); !ok || err != nil {
				t.Fatalf("no placeholder for %s: %v", l.name, err)
			}
		}
		s.release(l.name)
		if !exists(l.name) {
			t.Errorf("%s went while in use", l.name)
		}
		s.release(l.name)
		wantAbsent(t, l.name)
	}
	// Someone else's file, or one with something in it, isn't ours to remove.
	write(t, file.name, "{}")
	if ok, err := s.placeholder(file); ok || err != nil {
		t.Errorf("took over a real file: %v, %v", ok, err)
	}
	s2 := &Sandbox{placeholders: map[string]int{file.name: 1}}
	s2.release(file.name)
	if !exists(file.name) {
		t.Error("removed a file with content")
	}
}

// ~/.ssh/rc is locked and hidden. The mask covers it, and an empty file left in
// the real ~/.ssh by a daemon that died would be one sshd runs.
func TestNoPlaceholderUnderAMask(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	ssh := mkdir(t, filepath.Join(root, ".ssh"))
	rc := lockedName{filepath.Join(ssh, "rc"), false}
	p := &plan{folders: []access{{root, true}}, scratch: root, hidden: []string{ssh}, locked: []string{rc.name}, lockNames: []lockedName{rc}}
	var asked []string
	if _, _, err := bubblewrapArgs(p, root, func(l lockedName) (bool, error) { asked = append(asked, l.name); return false, nil }); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(asked, rc.name) {
		t.Errorf("asked for %s", rc.name)
	}
}

func TestPlaceholdersDontStandInForGitFiles(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	git := mkdir(t, filepath.Join(root, ".git"))
	p := &plan{folders: []access{{root, true}}, scratch: root}
	p.lockFolder(root)
	p.lockRepos()
	var asked []string
	bubblewrapArgs(p, root, func(l lockedName) (bool, error) { asked = append(asked, l.name); return false, nil })
	if slices.Contains(asked, filepath.Join(git, "commondir")) || slices.Contains(asked, filepath.Join(git, "config.worktree")) {
		t.Errorf("git would read an empty file: %v", asked)
	}
	for _, want := range []string{filepath.Join(git, "hooks"), filepath.Join(git, "config"), filepath.Join(root, ".mcp.json")} {
		if !slices.Contains(asked, want) {
			t.Errorf("no %s in %v", want, asked)
		}
	}
}

func TestGitPatternRefusesWhatGitObeys(t *testing.T) {
	t.Parallel()
	for path, locked := range map[string]bool{
		"/w/.git":                             true,
		"/w/.git/config":                      true,
		"/w/.git/config.worktree":             true,
		"/w/.git/commondir":                   true,
		"/w/.git/hooks":                       true,
		"/w/.git/hooks/pre-commit":            true,
		"/w/.GIT/Config":                      true,
		"/w/vendor/a/b/c/.git/config":         true,
		"/w/.git/worktrees/x/gitdir":          true,
		"/w/.git/worktrees/x/hooks/h":         true,
		"/w/.git/modules/libs/foo/config":     true,
		"/w/.git/modules/a/modules/b/hooks/h": true,
		"/w/.husky":                           true,
		"/w/.husky/pre-commit":                true,
		"/w/.HUSKY/_/h":                       true,
		"/w/.pre-commit-config.yaml":          true,
		"/w/lefthook.yml":                     true,
		"/w/.lefthook.json":                   true,
		"/w/x.husky/h":                        false,
		"/w/lefthook.yml.bak":                 false,
		"/w/.git/config.lock":                 false,
		"/w/.git/index":                       false,
		"/w/.git/HEAD":                        false,
		"/w/.git/refs/heads/config":           false,
		"/w/.git/worktrees/x/index":           false,
		"/w/.git/gitdir":                      false,
		"/w/.gitignore":                       false,
		"/w/.github/hooks/x":                  false,
		"/w/.gitmodules":                      false,
		"/w/x.git/config":                     false,
		"/w/hooks/config":                     false,
	} {
		if isGitLocked(path) != locked {
			t.Errorf("isGitLocked(%s) = %v", path, !locked)
		}
	}
}

func TestFindGitDirsLooksEverywhere(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	var want []string
	for _, repo := range []string{"", "vendor/a", "node_modules/b", ".hidden/c", "1/2/3/4/5/6"} {
		git := filepath.Join(root, repo, ".git")
		mkdir(t, git)
		want = append(want, git)
	}
	// Not a repository: what a git directory happens to hold.
	mkdir(t, filepath.Join(root, ".git", "modules", "m", ".git"))
	got := findGitDirs(root, repoScanDirs)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestFindGitDirsSpendsItsBudgetOnTheShallowest(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	mkdir(t, filepath.Join(root, "a", "b", "c", "d", ".git"))
	shallow := mkdir(t, filepath.Join(root, "z", ".git"))
	if got := findGitDirs(root, 3); !slices.Equal(got, []string{shallow}) {
		t.Errorf("got %v", got)
	}
}

// Rules are what Seatbelt's compile time grows with, so more repositories must
// not mean more of them.
func TestSeatbeltRulesDontGrowWithRepositories(t *testing.T) {
	t.Parallel()
	count := func(repos int) int {
		p := testPlan()
		for i := range repos {
			p.gitDirs = append(p.gitDirs, fmt.Sprintf("/work/r%d/.git", i))
			p.anchors = append(p.anchors, fmt.Sprintf("/work/r%d", i))
		}
		profile, _ := renderSeatbelt(p)
		return strings.Count(profile, "\n")
	}
	if few, many := count(1), count(500); few != many {
		t.Errorf("%d rules for one repository, %d for 500", few, many)
	}
}

// run simulates the classic BPF subset the filter uses.
func runFilter(t *testing.T, prog []bpfInsn, data [32]byte) uint32 {
	t.Helper()
	var acc uint32
	for pc := 0; pc < len(prog); pc++ {
		in := prog[pc]
		switch in.code {
		case bpfLdAbsW:
			acc = binary.LittleEndian.Uint32(data[in.k:])
		case bpfJeqK, bpfJgeK:
			hit := acc == in.k
			if in.code == bpfJgeK {
				hit = acc >= in.k
			}
			if hit {
				pc += int(in.jt)
			} else {
				pc += int(in.jf)
			}
		case bpfAndK:
			acc &= in.k
		case bpfRetK:
			return in.k
		default:
			t.Fatalf("unknown instruction %#x", in.code)
		}
	}
	t.Fatal("ran off the end")
	return 0
}

func call(audit, nr, arg0 uint32) [32]byte {
	var d [32]byte
	binary.LittleEndian.PutUint32(d[dataNr:], nr)
	binary.LittleEndian.PutUint32(d[dataArch:], audit)
	binary.LittleEndian.PutUint32(d[dataArg0:], arg0)
	return d
}

func pairCall(audit, nr, kind uint32) [32]byte {
	d := call(audit, nr, afUnix)
	binary.LittleEndian.PutUint32(d[dataArg1:], kind)
	return d
}

func TestSeccompFilter(t *testing.T) {
	t.Parallel()
	const refused = retErrno | uint32(syscall.EPERM)
	for arch, a := range seccompArches {
		off, err := seccompProgram(arch, false, false)
		if err != nil {
			t.Fatal(err)
		}
		on, err := seccompProgram(arch, true, true)
		if err != nil {
			t.Fatal(err)
		}
		full, err := seccompProgram(arch, true, false)
		if err != nil {
			t.Fatal(err)
		}
		const cloexec = 0o2000000
		cases := []struct {
			name string
			prog []bpfInsn
			data [32]byte
			want uint32
		}{
			{"read", off, call(a.audit, 0, 0), retAllow},
			{"unix socket", off, call(a.audit, a.socket, afUnix), retAllow},
			{"unix socket with network", on, call(a.audit, a.socket, afUnix), refused},
			{"unix socket with the whole machine", full, call(a.audit, a.socket, afUnix), retAllow},
			{"datagram pair", off, pairCall(a.audit, a.socketpair, sockDgram), retAllow},
			{"datagram pair with network", on, pairCall(a.audit, a.socketpair, sockDgram), refused},
			{"datagram pair with a flag", on, pairCall(a.audit, a.socketpair, sockDgram|cloexec), refused},
			{"datagram pair with the whole machine", full, pairCall(a.audit, a.socketpair, sockDgram), retAllow},
			{"stream pair with network", on, pairCall(a.audit, a.socketpair, syscall.SOCK_STREAM), retAllow},
			{"read with network", on, call(a.audit, 0, 0), retAllow},
			{"inet off", off, call(a.audit, a.socket, afInet), refused},
			{"inet6 off", off, call(a.audit, a.socket, afInet6), refused},
			{"packet off", off, call(a.audit, a.socket, afPacket), refused},
			{"vsock off", off, call(a.audit, a.socket, afVsock), refused},
			{"inet on", on, call(a.audit, a.socket, afInet), retAllow},
			{"vsock on", on, call(a.audit, a.socket, afVsock), refused},
			{"vsock with the whole machine", full, call(a.audit, a.socket, afVsock), refused},
			{"io_uring_setup", on, call(a.audit, 425, 0), refused},
			{"io_uring_enter", on, call(a.audit, 426, 0), refused},
			{"io_uring_register", on, call(a.audit, 427, 0), refused},
			{"other arch", on, call(0x40000003, 0, 0), refused},
		}
		for _, c := range cases {
			if got := runFilter(t, c.prog, c.data); got != c.want {
				t.Errorf("%s %s: %#x, want %#x", arch, c.name, got, c.want)
			}
		}
		if a.x32 {
			if got := runFilter(t, on, call(a.audit, x32Bit+41, afInet)); got != refused {
				t.Errorf("x32 call allowed: %#x", got)
			}
		}
	}
	if _, err := seccompProgram("riscv64", false, false); !errors.Is(err, ErrUnavailable) {
		t.Errorf("unknown arch: %v", err)
	}
}

func TestSeccompFileHasNoName(t *testing.T) {
	t.Parallel()
	f, err := seccompFile("arm64", false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 || len(data)%8 != 0 {
		t.Errorf("%d bytes", len(data))
	}
	wantAbsent(t, f.Name())
}

// fakeBackend runs whatever a test says in place of the real wrapper.
type fakeBackend struct{ argv []string }

func (fakeBackend) systemRoots() []string { return nil }
func (fakeBackend) argSpace() int         { return 1 << 20 }
func (fakeBackend) wrapper() bool         { return false }
func (f fakeBackend) wrap(*Sandbox, *plan, []string, string) ([]string, []*os.File, error) {
	return f.argv, nil, nil
}

func TestProbeCatchesASandboxThatRunsNothing(t *testing.T) {
	t.Parallel()
	for name, argv := range map[string][]string{
		"exits 0 without running anything": {"/usr/bin/true"},
		"fails":                            {"/usr/bin/false"},
	} {
		t.Run(name, func(t *testing.T) {
			if !exists(argv[0]) {
				unmet(t, "no %s here", argv[0])
			}
			s, err := build(Options{
				Policy:   func() (Policy, error) { return Policy{}, nil },
				Home:     t.TempDir(),
				OmniHome: t.TempDir(),
				Scratch:  t.TempDir(),
			}, fakeBackend{argv})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.probe(); !errors.Is(err, ErrUnavailable) {
				t.Errorf("probe: %v", err)
			}
		})
	}
}

func TestNewRefusesASandboxThatDoesntWork(t *testing.T) {
	backendFor = func(string) (backend, error) { return fakeBackend{[]string{"/bin/sh", "-c", "exit 0"}}, nil }
	defer func() { backendFor = newBackend }()
	_, err := New(Options{
		Policy:   func() (Policy, error) { return Policy{}, nil },
		Home:     t.TempDir(),
		OmniHome: t.TempDir(),
	})
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("got %v", err)
	}
}

func TestNoBackendIsAnError(t *testing.T) {
	t.Parallel()
	if _, err := newBackend("plan9"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("got %v", err)
	}
	if _, err := New(Options{}); err == nil {
		t.Error("no policy accepted")
	}
}

func TestExplainNeverAsksForMoreThanItCanSay(t *testing.T) {
	t.Parallel()
	s, err := build(Options{
		Policy: func() (Policy, error) {
			return Policy{Folders: []event.Folder{{Path: "/work", Access: event.AccessRW}}}, nil
		},
		Home: "/nonexistent-home", OmniHome: "/nonexistent-omni", Scratch: t.TempDir(),
	}, fakeBackend{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ output, want string }{
		{"hello", ""},
		{"exit status 1", ""},
		{"bwrap: Can't mount proc on /newroot/proc: Operation not permitted", "did not run"},
		{"sandbox-exec: sandbox_apply: Operation not permitted", "did not run"},
		{"curl: (6) Could not resolve host: example.com", `"escalate":"network"`},
		{"cat: /elsewhere/f: Operation not permitted", "outside this session's folders"},
		{"touch: cannot touch '/elsewhere/f': Read-only file system", "outside this session's folders"},
		{"rm: x: Permission denied", "can write to: /work"},
		{"cat: /nonexistent-omni/run/s: Operation not permitted", "no grant can open it"},
	}
	for _, c := range cases {
		got := s.Explain(c.output)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%q: got %q", c.output, got)
		}
	}
}

func TestExplainDoesNotAskForNetworkForASocket(t *testing.T) {
	t.Parallel()
	s, err := build(Options{
		Policy: func() (Policy, error) {
			return Policy{Folders: []event.Folder{{Path: "/work", Access: event.AccessRW}}}, nil
		},
		Home: "/nonexistent-home", OmniHome: "/nonexistent-omni", Scratch: t.TempDir(),
	}, fakeBackend{})
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{
		"dial unix /work/app.sock: connect: operation not permitted",
		"curl: (7) Failed to connect to /work/app.sock: Operation not permitted",
	} {
		if got := s.Explain(output); strings.Contains(got, `"escalate":"network"`) {
			t.Errorf("%q: asks for network: %q", output, got)
		}
	}
}

func TestConfineOnEveryEscalation(t *testing.T) {
	t.Parallel()
	s, err := build(Options{
		Policy:   func() (Policy, error) { return Policy{}, nil },
		Home:     t.TempDir(),
		OmniHome: t.TempDir(),
		Scratch:  t.TempDir(),
	}, seatbelt{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Confine(tools.Command{Argv: []string{"x"}, Dir: s.Scratch(), Escalation: "root"}); err == nil {
		t.Error("an unknown escalation went through")
	}
	if _, err := s.Confine(tools.Command{Dir: s.Scratch()}); err == nil {
		t.Error("an empty command went through")
	}
}

// An approval states these, so a person reads the same thing the plan does.
func TestEscalationPlansWhatAnApprovalStates(t *testing.T) {
	t.Parallel()
	s, err := build(Options{
		Policy:   func() (Policy, error) { return Policy{}, nil },
		Home:     t.TempDir(),
		OmniHome: t.TempDir(),
		Scratch:  t.TempDir(),
	}, seatbelt{})
	if err != nil {
		t.Fatal(err)
	}
	giveProxy(t, s)
	rootWrite := func(p *plan) bool {
		return slices.ContainsFunc(p.folders, func(a access) bool { return a.path == "/" && a.write })
	}
	for _, c := range []struct {
		level         event.Escalation
		network, full bool
	}{
		{"", false, false},
		{event.EscalateNetwork, true, false},
		{event.EscalateFull, true, true},
	} {
		p, err := s.plan(c.level)
		if err != nil {
			t.Fatal(err)
		}
		if p.network != c.network || rootWrite(p) != c.full || p.proxied != (c.network && !c.full) {
			t.Errorf("%q: network %v, through the proxy %v, writes everywhere %v", c.level, p.network, p.proxied, rootWrite(p))
		}
		cmd, err := s.Confine(tools.Command{Argv: []string{"x"}, Dir: s.Scratch(), Escalation: c.level})
		if err != nil {
			t.Fatal(err)
		}
		if cmd.Escalation != c.level {
			t.Errorf("confined to %q, asked for %q", cmd.Escalation, c.level)
		}
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
	}
}

func TestProfilesNameNoHomeDirectory(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(`/(Users|home)/`)
	for name, text := range map[string]string{"base": seatbeltBase, "network": seatbeltNetwork, "floor": seatbeltFloor, "gpu": seatbeltGPU, "bwrap": bubblewrapBase} {
		if re.MatchString(text) {
			t.Errorf("%s names a home directory", name)
		}
	}
}

// A place another command holds looks like any folder, and it goes when the last
// user gives it back, so each command has to take a share of it.
func TestAFrozenRepositoryTakesAShareInItsPlace(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	mkdir(t, filepath.Join(root, ".git"))
	mkdir(t, filepath.Join(root, ".omni"))
	link := filepath.Join(root, "vendor")
	if err := os.Symlink(".git", link); err != nil {
		t.Fatal(err)
	}
	var asked []string
	p := &plan{folders: []access{{root, true}}, anchors: []string{link}}
	_, held, err := planMounts(p, []string{root}, func(l lockedName) (bool, error) {
		asked = append(asked, l.name)
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	place := filepath.Join(root, ".omni")
	if !slices.Contains(asked, place) || !slices.Contains(held, place) {
		t.Fatalf("asked %v, held %v", asked, held)
	}
}

// A sandboxed command can't send Apple events, so it can't have the Finder move a
// file to the Trash (osascript ... move POSIX file ... to trash, delete, and the like)
// however the script is written: tools.TrashMisuse needn't read every way of saying
// it. Apple events go through the appleeventsd service, which no profile names.
func TestSeatbeltSendsNoAppleEvents(t *testing.T) {
	t.Parallel()
	for name, profile := range map[string]string{"base": seatbeltBase, "library": seatbeltLibrary, "network": seatbeltNetwork, "egress": seatbeltEgress, "gpu": seatbeltGPU} {
		for _, banned := range []string{"appleevent", "coreservices", "(allow mach-lookup)", "(allow appleevent-send"} {
			if strings.Contains(strings.ToLower(profile), strings.ToLower(banned)) {
				t.Errorf("the %s profile names %s", name, banned)
			}
		}
	}
}
