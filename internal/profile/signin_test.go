package profile

import "testing"

func TestClaudeStatus(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		want SignIn
	}{
		"subscription": {`{"loggedIn":true,"authMethod":"claude.ai","email":"a@b.c","orgName":"Acme","subscriptionType":"max"}`, SignIn{Known: true, SignedIn: true, Method: "claude.ai", Plan: "max"}},
		"signed out":   {`{"loggedIn":false,"authMethod":"none"}`, SignIn{Known: true}},
		"no answer":    {`{"something":"else"}`, SignIn{}},
		"not json":     {"Error: nope", SignIn{}},
		"empty":        {"", SignIn{}},
		"odd method":   {`{"loggedIn":true,"authMethod":"a b\n<script>"}`, SignIn{Known: true, SignedIn: true}},
	} {
		if got := parseClaudeStatus(c.out); got != c.want {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

func TestCodexStatus(t *testing.T) {
	for out, want := range map[string]SignIn{
		"Logged in using ChatGPT\n":                {Known: true, SignedIn: true, Method: "chatgpt"},
		"Logged in using an API key - sk-***abc\n": {Known: true, SignedIn: true, Method: "api_key"},
		"Logged in using something new\n":          {Known: true, SignedIn: true},
		"Not logged in\n":                          {Known: true},
		"":                                         {},
		"error: config broken\n":                   {},
	} {
		if got := parseCodexStatus(out); got != want {
			t.Errorf("%q: got %+v", out, got)
		}
	}
}

func TestLocate(t *testing.T) {
	p := &Profile{Name: "x", Binary: "omni-no-such-binary"}
	if _, err := p.Locate(""); err == nil {
		t.Fatal("found a binary that isn't there")
	}
	if got, err := p.Locate("/bin/sh"); err != nil || got != "/bin/sh" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := p.Locate("/no/such/binary"); err == nil {
		t.Fatal("found a configured binary that isn't there")
	}
	t.Setenv("PATH", "/bin")
	if got, err := (&Profile{Name: "x", Binary: "sh"}).Locate(""); err != nil || got != "/bin/sh" {
		t.Fatalf("%q %v", got, err)
	}
}
