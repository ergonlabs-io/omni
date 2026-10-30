//go:build unix && !darwin

package tools

import "errors"

// groupMembers only exists for macOS, whose killpg refuses more than others.
func groupMembers(int) ([]int, error) {
	return nil, errors.New("tools: group members are not listed on this platform")
}
