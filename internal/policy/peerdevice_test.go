package policy

import (
	"strings"
	"testing"
)

// A paired device's message carries its pin's key; a local session's doesn't. A
// pattern written for local sessions must not let paired devices in (C3-18 M3).
func TestAWildcardForLocalSessionsDoesNotReachAPairedDevice(t *testing.T) {
	device := keyed("priya-mac", keyA, "chat")
	local := message("laptop/shop/frontend", "chat")
	for _, c := range []struct {
		rules         string
		device, local Decision
	}{
		{"peer * chat allow", Deny, Allow},
		{"peer * * allow", Deny, Allow},
		{"peer priya-* chat allow", Deny, Deny},
		{"peer priya-ma? chat allow", Deny, Deny},
		{"peer * chat ask", Deny, Ask},
		// Naming it, its key or all devices on purpose lets it in.
		{"peer priya-mac chat allow", Allow, Deny},
		{"peer key:" + keyA + " chat allow", Allow, Deny},
		{"peer device:* chat allow", Allow, Deny},
		{"peer device:priya-* chat allow", Allow, Deny},
		{"peer device:sam-* chat allow", Deny, Deny},
		// A deny with any pattern still holds for a device, so it can't be slipped past.
		{"peer * chat deny\npeer device:* chat allow", Deny, Deny},
		{"peer priya-* * deny\npeer priya-mac chat allow", Deny, Deny},
	} {
		e := New(Layers{User: rules(t, c.rules)})
		if got := check(t, e, device).Decision; got != c.device {
			t.Errorf("%q, a paired device: %s, want %s", c.rules, got, c.device)
		}
		if got := check(t, e, local).Decision; got != c.local {
			t.Errorf("%q, a local session: %s, want %s", c.rules, got, c.local)
		}
	}
}

// Local sessions' rules read as they did: a pattern crosses /, and parent and child
// are names like any other.
func TestLocalSessionRulesAreUnchanged(t *testing.T) {
	e := New(Layers{User: rules(t, "peer */backend * allow\npeer laptop/shop/* ask:orders ask\npeer parent urgent deny")})
	for _, c := range []struct {
		q    Query
		want Decision
	}{
		{message("laptop/shop/backend", "chat"), Allow},
		{message("laptop/shop/frontend", "ask:orders"), Ask},
		{message("laptop/shop/frontend", "chat"), Deny},
		{message("parent", "urgent"), Deny},
		{message("parent", "chat"), Allow}, // omni's default
		{message("child", "chat"), Allow},
	} {
		if got := check(t, e, c.q).Decision; got != c.want {
			t.Errorf("%+v: %s, want %s", c.q, got, c.want)
		}
	}
}

// None of omni's own rules lets a paired device in: allowing them all is something
// a person writes.
func TestNoDefaultLetsAPairedDeviceIn(t *testing.T) {
	for _, scope := range []string{"chat", "ask", "answer", "urgent", "wake"} {
		if got := check(t, New(Layers{}), keyed("priya-mac", keyA, scope)).Decision; got != Deny {
			t.Errorf("%s: %s", scope, got)
		}
	}
	for _, r := range defaults {
		if strings.HasPrefix(r.name, devicePrefix) || strings.HasPrefix(r.name, keyPrefix) {
			t.Errorf("a default names devices: %s", r.text)
		}
	}
}

func TestParseRefusesABadDevicePattern(t *testing.T) {
	for _, rule := range []string{"peer device: * allow", "peer device:priya/x * allow"} {
		if _, err := Parse("file", rule); err == nil || !strings.Contains(err.Error(), "device:") {
			t.Errorf("%q: %v", rule, err)
		}
	}
	if _, err := Parse("file", "tool device:x * ask"); err != nil {
		t.Error(err)
	}
}
