package event

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScrubURLKeepsTheSiteAndPageOnly(t *testing.T) {
	for in, want := range map[string]string{
		"https://shop.example/cart":                  "https://shop.example/cart",
		"https://shop.example/cart?token=SECRET":     "https://shop.example/cart?…",
		"https://shop.example/a?x=1#frag":            "https://shop.example/a?…#…",
		"https://shop.example/a#access_token=SECRET": "https://shop.example/a#…",
		"https://user:SECRET@shop.example/a":         "https://shop.example/a",
		"http://127.0.0.1:8080?code=SECRET":          "http://127.0.0.1:8080?…",
		"wss://live.example/socket?sid=SECRET":       "wss://live.example/socket?…",
		"https://shop.example/a#":                    "https://shop.example/a",
		"https://a.example/p#x?token=SECRET":         "https://a.example/p#…",
		"not a url ?token=x":                         "not a url ?token=x",
	} {
		if got := ScrubURLs(in); got != want {
			t.Errorf("ScrubURLs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScrubURLsFindsAddressesInText(t *testing.T) {
	got := ScrubURLs(`went to https://bank.example/login?otp=SECRET, then "http://x.example/?q=SECRET".`)
	if strings.Contains(got, "SECRET") || !strings.Contains(got, "https://bank.example/login?…") {
		t.Fatalf("got %q", got)
	}
}

func TestScrubJSONFindsEscapedAddresses(t *testing.T) {
	raw := json.RawMessage(`{"url":"https://a.example/?a=1&token=SECRET","n":3,"list":["see https://b.example/x?k=SECRET"],"https://c.example/?k=SECRET":true}`)
	got := string(ScrubJSON(raw))
	if strings.Contains(got, "SECRET") {
		t.Fatalf("got %s", got)
	}
	if !strings.Contains(got, `"n":3`) {
		t.Fatalf("a number changed: %s", got)
	}
	if bad := ScrubJSON(json.RawMessage(`not json https://a.example/?k=SECRET`)); strings.Contains(string(bad), "SECRET") || !json.Valid(bad) {
		t.Fatalf("got %s", bad)
	}
}

// BR-43: JSON may spell "/" as "\/", so there may be no literal "://" in the bytes.
func TestScrubJSONDecodesBeforeLooking(t *testing.T) {
	raw := json.RawMessage(`{"url":"https:\/\/a.example\/reset?token=SECRET#frag-SECRET","note":"see https:\/\/b.example\/?k=SECRET"}`)
	got := string(ScrubJSON(raw))
	if strings.Contains(got, "SECRET") || !strings.Contains(got, "https://a.example/reset?…#…") {
		t.Fatalf("got %s", got)
	}
}

// BR-43: what is under an address key is an address in any spelling.
func TestScrubJSONScrubsAddressKeysWhateverTheScheme(t *testing.T) {
	for in, want := range map[string]string{
		"bank.example/?token=SECRET":          "bank.example/?…",
		"bank.example/p#SECRET":               "bank.example/p#…",
		"localhost:3000/x?token=SECRET":       "localhost:3000/x?…",
		"javascript:fetch('/x?t=SECRET')":     "javascript:…",
		"data:text/html,SECRET":               "data:…",
		"mailto:a@b.example?body=SECRET":      "mailto:…",
		"file:///home/u/SECRET?x=1":           "file:///home/u/SECRET?…",
		"/relative/path":                      "/relative/path",
		"ftp://u:SECRET@h.example/f?k=SECRET": "ftp://h.example/f?…",
	} {
		raw, _ := json.Marshal(map[string]any{"arguments": map[string]any{"url": in}})
		got := string(ScrubJSON(raw))
		if strings.Contains(got, "SECRET") && !strings.Contains(want, "SECRET") {
			t.Errorf("%q kept a secret: %s", in, got)
		}
		if !strings.Contains(got, want) {
			t.Errorf("%q: got %s, want it to hold %q", in, got, want)
		}
	}
}

// M1: "://" later in a value doesn't make it a web address.
func TestScrubAddressWithASchemeSeparatorLaterOn(t *testing.T) {
	for _, in := range []string{
		"bank.example/reset?token=SECRET&next=https://x.example/",
		"javascript:fetch('/x?t=SECRET')//https://x",
		"data:text/html,SECRET<a href=https://x>",
	} {
		raw, _ := json.Marshal(map[string]any{"url": in})
		if got := string(ScrubJSON(raw)); strings.Contains(got, "SECRET") {
			t.Errorf("%q kept its secret: %s", in, got)
		}
	}
}

// L5: only what could be an address is rewritten, and what has nothing to scrub is
// returned as it came.
func TestScrubJSONLeavesWhatIsNotAnAddress(t *testing.T) {
	raw := json.RawMessage(`{"href":"What is this? #1", "b":1,"a":2}`)
	if got := ScrubJSON(raw); string(got) != string(raw) {
		t.Fatalf("got %s", got)
	}
}

// M2: field names are read as the mcp tool's decoder reads them, without case, and
// arguments may come as a JSON string.
func TestWithholdTypedCallReadsNamesWithoutCase(t *testing.T) {
	for _, in := range []string{
		`{"Server":"omni.browser","Tool":"browser_type","Arguments":{"ref":"e1","text":"hunter2"}}`,
		`{"server":"s","tool":"browser_type","arguments":{"ref":"e1","Text":"hunter2"}}`,
		`{"server":"s","tool":"browser_type","arguments":"{\"ref\":\"e1\",\"text\":\"hunter2\"}"}`,
		`{"server":"s","tool":"browser_type","arguments":"hunter2"}`,
		`{"server":"s","tool":"browser_type","arguments":["hunter2"]}`,
	} {
		got := string(WithholdTypedCall(json.RawMessage(in)))
		if strings.Contains(got, "hunter2") || !json.Valid([]byte(got)) {
			t.Errorf("%s -> %s", in, got)
		}
	}
	other := `{"server":"s","tool":"browser_read","arguments":{"text":"x"}}`
	if got := string(WithholdTypedCall(json.RawMessage(other))); got != other {
		t.Errorf("another tool's call changed: %s", got)
	}
}

// L1: a text is withheld once.
func TestWithholdTypedCallIsIdempotent(t *testing.T) {
	once := WithholdTypedCall(json.RawMessage(`{"server":"s","tool":"browser_type","arguments":{"ref":"e1","text":"hunter2"}}`))
	if twice := WithholdTypedCall(once); string(twice) != string(once) {
		t.Fatalf("once %s, twice %s", once, twice)
	}
	str := WithholdTypedCall(json.RawMessage(`{"server":"s","tool":"browser_type","arguments":"{\"text\":\"hunter2\"}"}`))
	if twice := WithholdTypedCall(str); string(twice) != string(str) {
		t.Fatalf("once %s, twice %s", str, twice)
	}
}

// Arguments that a provider keeps as a string of JSON are scrubbed as the JSON they
// are: a scheme-less address has no "://" to find, and JSON spells "/" as "\/".
func TestScrubJSONScrubsJSONHeldInAString(t *testing.T) {
	for name, url := range map[string]string{
		"scheme-less":     `bank.example/r?token=BR43SECRET`,
		"escaped slashes": `https:\\/\\/bank.example\\/r?token=BR43SECRET`,
	} {
		t.Run(name, func(t *testing.T) {
			inner := `{"server":"omni.browser","tool":"browser_navigate","arguments":{"url":"` + url + `"}}`
			outer, _ := json.Marshal(map[string]string{"arguments": inner})
			got := string(ScrubJSON(outer))
			if strings.Contains(got, "BR43SECRET") || !strings.Contains(got, "browser_navigate") {
				t.Errorf("%s", got)
			}
		})
	}
	// Text that only looks like JSON is scrubbed as text.
	if got := string(ScrubJSON(json.RawMessage(`{"note":"{not json https://a.example/?t=BR43SECRET"}`))); strings.Contains(got, "BR43SECRET") {
		t.Errorf("%s", got)
	}
}
