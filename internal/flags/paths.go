package flags

import (
	"path"
	"regexp"
	"strings"
)

var (
	testDirs   = map[string]bool{"tests": true, "test": true, "__tests__": true, "spec": true, "specs": true}
	testSuffix = regexp.MustCompile(`(?:_test\.(?:go|py|rb|rs|c|cc|cpp|exs)|\.(?:test|spec)\.(?:[cm]?[jt]sx?|vue|svelte)|_spec\.(?:rb|js|ts)|\.snap)$`)
	// camelTest is FooTest.java: the capital is what tells it from contest.java.
	camelTest  = regexp.MustCompile(`[a-z0-9](?:Test|Tests|Spec)\.(?:java|kt|scala|cs|php|swift)$`)
	testPrefix = regexp.MustCompile(`^test_[^/]*\.(?:py|c|cc|cpp)$`)
	docExt     = map[string]bool{".md": true, ".txt": true, ".rst": true, ".adoc": true, ".mdx": true}
	dataExt    = map[string]bool{".json": true, ".yaml": true, ".yml": true, ".toml": true, ".lock": true, ".csv": true, ".snap": true, ".sum": true, ".mod": true, ".xml": true, ".ini": true, ".cfg": true}
)

// IsTestPath says whether a path is a test by the usual conventions of the
// languages: _test.go, test_*.py, *_test.py, *.spec.ts, *.test.js, a tests/
// directory and so on. Fixtures and golden files are not: a new one comes with
// every new test.
func IsTestPath(p string) bool {
	p = strings.ReplaceAll(p, `\`, "/")
	if camelTest.MatchString(p) {
		return true
	}
	p = strings.ToLower(p)
	base := path.Base(p)
	if base == "conftest.py" || testSuffix.MatchString(p) || testPrefix.MatchString(base) {
		return true
	}
	dir := path.Dir(p)
	for _, seg := range strings.Split(dir, "/") {
		if testDirs[seg] {
			return true
		}
	}
	return false
}

func isDocPath(p string) bool {
	base := strings.ToLower(path.Base(p))
	return docExt[path.Ext(base)] || base == "license" || base == "changelog"
}

// isCodePath is a file whose edit a test can say something about.
func isCodePath(p string) bool {
	return !isDocPath(p) && !IsTestPath(p) && !dataExt[strings.ToLower(path.Ext(p))]
}
