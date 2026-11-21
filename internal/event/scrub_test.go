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
