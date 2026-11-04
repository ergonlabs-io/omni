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
