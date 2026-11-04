package nodebundle

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var stableVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var rangeToken = regexp.MustCompile(`^(\^|~|>=|<=|>|<|=)?([0-9]+(?:\.[0-9]+){0,2})(-0)?$`)

// Satisfies implements the stable npm range forms used by these lockfiles. Unknown
// syntax fails closed, including tags, URLs, prerelease pins and wildcard overrides.
func Satisfies(version, constraint string) (bool, error) {
	if !stableVersion.MatchString(version) {
		return false, fmt.Errorf("%q isn't an exact stable version", version)
	}
	v, _, err := versionParts(version)
	if err != nil {
		return false, err
	}
	matched := false
	for _, branch := range strings.Split(constraint, "||") {
		branch = regexp.MustCompile(`(>=|<=|>|<|=)\s+`).ReplaceAllString(strings.TrimSpace(branch), "$1")
		tokens := strings.Fields(branch)
		if len(tokens) == 0 {
			return false, fmt.Errorf("empty version range %q", constraint)
		}
		all := true
		for _, token := range tokens {
			m := rangeToken.FindStringSubmatch(token)
			if m == nil {
				return false, fmt.Errorf("unsupported version range %q", constraint)
			}
			lower, count, err := versionParts(m[2])
			if err != nil {
				return false, err
			}
			// Only -0 lower bounds are supported; every stable release at that
			// numeric version follows its -0 prerelease.
			if m[3] != "" && m[1] != "^" {
				return false, fmt.Errorf("unsupported prerelease range %q", constraint)
			}
			if count < 3 && (m[1] == ">" || m[1] == "<=") {
				return false, fmt.Errorf("unsupported partial comparator %q", constraint)
			}
			cmp := slices.Compare(v[:], lower[:])
			ok := false
			switch m[1] {
			case ">=":
				ok = cmp >= 0
			case ">":
				ok = cmp > 0
			case "<=":
				ok = cmp <= 0
			case "<":
				ok = cmp < 0
			case "^", "~", "", "=":
				if count == 3 && (m[1] == "" || m[1] == "=") {
					ok = cmp == 0
					break
				}
				upper := lower
				index := count - 1
				if m[1] == "^" {
					index = 0
					for index < count-1 && lower[index] == 0 {
						index++
					}
				} else if m[1] == "~" && count > 1 {
					index = 1
				}
				upper[index]++
				for i := index + 1; i < 3; i++ {
					upper[i] = 0
				}
				ok = cmp >= 0 && slices.Compare(v[:], upper[:]) < 0
			}
			all = all && ok
		}
		matched = matched || all
	}
	return matched, nil
}

func versionParts(raw string) ([3]int, int, error) {
	var v [3]int
	parts := strings.Split(raw, ".")
	if len(parts) > 3 {
		return v, 0, fmt.Errorf("invalid version %q", raw)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || (len(p) > 1 && p[0] == '0') {
			return v, 0, fmt.Errorf("invalid version %q", raw)
		}
		v[i] = n
	}
	return v, len(parts), nil
}
