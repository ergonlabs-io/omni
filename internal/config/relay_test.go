package config

import (
	"fmt"
	"strings"
	"testing"
)

func TestRelayIsOffByDefault(t *testing.T) {
	e := budgetFile(t, "")
	if len(e.Relay.URLs) != 0 || e.Relay.Source != "" {
		t.Fatalf("%+v", e.Relay)
	}
	if r := rowOf(e, "relay.urls"); r != nil {
		t.Errorf("row %+v with no relays set", r)
	}
}

func TestRelayURLsLoadInOrder(t *testing.T) {
	e := budgetFile(t, "[relay]\nurls = [\"wss://b.example.com/\", \"wss://a.example.com:8443/omni\"]\n")
	if e.HasErrors() {
		t.Fatal(e.Check())
	}
	want := []string{"wss://b.example.com", "wss://a.example.com:8443/omni"}
	if fmt.Sprint(e.Relay.URLs) != fmt.Sprint(want) {
		t.Fatalf("urls = %v, want %v", e.Relay.URLs, want)
	}
	if r := rowOf(e, "relay.urls"); r == nil || r.Value != strings.Join(want, ", ") || !strings.Contains(r.Source, "omni.conf:") {
		t.Errorf("row %+v", r)
	}
}

func TestRelayURLsAreSpelledOneWay(t *testing.T) {
	for raw, want := range map[string]string{
		"WSS://Relay.Example.COM:443/":      "wss://relay.example.com",
		"wss://relay.example.com:8443/Omni": "wss://relay.example.com:8443/Omni",
		"wss://[::1]:443":                   "wss://[::1]",
		"wss://[::1]:9000":                  "wss://[::1]:9000",
	} {
		got, err := CheckRelayURL(raw)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", raw, got, err, want)
		}
	}
	e := budgetFile(t, "[relay]\nurls = [\"wss://relay.example.com\", \"WSS://RELAY.example.com:443\"]\n")
	if !strings.Contains(fmt.Sprint(e.Check()), "listed twice") {
		t.Errorf("one relay spelt two ways: %v", e.Check())
	}
}

func TestRelayRefusesBadURLsWhole(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{`urls = ["ws://127.0.0.1:8443"]`, "isn't wss://"},
		{`urls = ["https://relay.example.com"]`, "isn't wss://"},
		{`urls = ["wss://relay.example.com", "wss://me:hunter2@relay.example.com"]`, "user name or password"},
		{`urls = ["wss://relay.example.com?x=1"]`, "query or fragment"},
		{`urls = ["wss://relay.example.com#x"]`, "query or fragment"},
		{`urls = ["wss://"]`, "isn't a wss://host"},
		{`urls = ["wss://a.example.com", "wss://a.example.com/"]`, "listed twice"},
		{`urls = ["wss://1.example", "wss://2.example", "wss://3.example", "wss://4.example", "wss://5.example", "wss://6.example", "wss://7.example", "wss://8.example", "wss://9.example"]`, "more than the 8"},
	} {
		e := budgetFile(t, "[relay]\n"+c.body+"\n")
		if !e.HasErrors() || !strings.Contains(fmt.Sprint(e.Check()), c.want) {
			t.Errorf("%s: %v, want an error saying %q", c.body, e.Check(), c.want)
		}
		if len(e.Relay.URLs) != 0 {
			t.Errorf("%s: kept %v", c.body, e.Relay.URLs)
		}
		if strings.Contains(fmt.Sprint(e.Check()), "hunter2") {
			t.Errorf("%s: the error repeats the password: %v", c.body, e.Check())
		}
	}
}

func TestRelayUnknownKeyIsReported(t *testing.T) {
	e := budgetFile(t, "[relay]\nurl = [\"wss://relay.example.com\"]\n")
	if !strings.Contains(fmt.Sprint(e.Check()), "relay.url") {
		t.Errorf("%v", e.Check())
	}
}

func TestProjectCantSetRelays(t *testing.T) {
	_, err := ParseProjectSettings("[relay]\nurls = [\"wss://relay.example.com\"]\n")
	if err == nil || !strings.Contains(err.Error(), "[relay] table") {
		t.Fatalf("%v", err)
	}
}
