package event

import "testing"

// A mark says its way in by name. One written before it did is read from its source,
// the way the daemon wrote those.
func TestTaintWay(t *testing.T) {
	for _, tc := range []struct {
		mark Taint
		want TaintVia
	}{
		{Taint{Source: "mcp:github", Via: TaintViaMCP}, TaintViaMCP},
		{Taint{Source: "anything", Via: TaintViaMessage}, TaintViaMessage},
		{Taint{Source: "bash:network"}, TaintViaNetwork},
		{Taint{Source: "bash:egress:pypi.org"}, TaintViaEgress},
		{Taint{Source: "mcp:docs"}, TaintViaMCP},
		{Taint{Source: "browser"}, TaintViaBrowser},
		{Taint{Source: "file:read"}, TaintViaFile},
		{Taint{Source: "doc:fetched"}, TaintViaDocument},
		{Taint{Source: "attachment"}, TaintViaAttachment},
		{Taint{Source: "parent"}, TaintViaParent},
		{Taint{Source: "skillrun"}, TaintViaSkill},
		{Taint{Source: "laptop/shop/orders"}, ""},
		// A name that only starts like a way in isn't one.
		{Taint{Source: "bash:networking"}, ""},
	} {
		if got := tc.mark.Way(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.mark, got, tc.want)
		}
	}
}
