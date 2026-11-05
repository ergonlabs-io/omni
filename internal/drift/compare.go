package drift

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Compare describes only changes, including hash changes of equal-sized parts.
// Estimates are labeled because normalization and bytes/3 are not a tokenizer.
func Compare(agent, from, to string, a, b Fingerprint) string {
	var changes []string
	sizeChange := func(label string, a, b Part) {
		if a.Hash == b.Hash {
			return
		}
		if a.Tokens == b.Tokens {
			changes = append(changes, label+" changed")
			return
		}
		changes = append(changes, fmt.Sprintf("%s %s tokens/turn (est.)", label, signed(b.Tokens-a.Tokens)))
	}
	sizeChange("system prompt", a.System, b.System)
	var added, removed, changed []string
	for name, p := range b.ByTool {
		if old, ok := a.ByTool[name]; !ok {
			added = append(added, "+"+name)
		} else if p.Hash != old.Hash {
			changed = append(changed, "~"+name)
		}
	}
	for name := range a.ByTool {
		if _, ok := b.ByTool[name]; !ok {
			removed = append(removed, "−"+name)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	slices.Sort(changed)
	tools := append(append(added, removed...), changed...)
	if len(tools) > 0 {
		// A changed MCP catalog can contain thousands of names. Keep the terminal
		// warning short; individual hashes remain available in the fingerprint.
		suffix := ""
		if len(tools) > 8 {
			suffix = fmt.Sprintf(" (+%d more)", len(tools)-8)
			tools = tools[:8]
		}
		changes = append(changes, "tools: "+strings.Join(tools, " ")+suffix)
		if a.Tools.Tokens != b.Tools.Tokens {
			changes = append(changes, "tool definitions "+signed(b.Tools.Tokens-a.Tools.Tokens)+" tokens/turn (est.)")
		}
	}
	if a.Effort.Hash != b.Effort.Hash {
		changes = append(changes, "effort/thinking changed")
	}
	if a.Cache.Hash != b.Cache.Hash {
		before, after := cacheLabel(a.Cache), cacheLabel(b.Cache)
		if before != "" && after != "" {
			changes = append(changes, "cache TTL "+before+" → "+after)
		} else {
			changes = append(changes, "cache TTL changed")
		}
	}
	if len(changes) == 0 {
		return ""
	}
	return agent + " " + from + " → " + to + ": " + strings.Join(changes, ", ")
}

func signed(n int64) string {
	sign := "+"
	if n < 0 {
		sign = "−"
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return sign + s
}
