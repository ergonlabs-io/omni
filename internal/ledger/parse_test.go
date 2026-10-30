package ledger

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func parseString(body, provider string) Response {
	return Parse(strings.NewReader(body), provider, 200)
}

func wantCount(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s is unknown, want %d", name, want)
	} else if *got != want {
		t.Errorf("%s = %d, want %d", name, *got, want)
	}
}

func TestMissingFieldsAreUnknownAndZeroIsKnown(t *testing.T) {
	r := parseString(`{"usage":{"input_tokens":0,"cache_read_input_tokens":null,"output_tokens":4}}`, ProviderAnthropic)
	wantCount(t, "Uncached", r.Uncached, 0)
	wantCount(t, "Output", r.Output, 4)
	if r.CacheRead != nil {
		t.Errorf("a null count must stay unknown, got %d", *r.CacheRead)
	}
	if r.CacheWrite != nil || r.CacheWrite5m != nil || r.CacheWrite1h != nil {
		t.Error("an absent count must stay unknown")
	}
	if len(r.Flags) != 0 {
		t.Errorf("flags = %v", r.Flags)
	}
}

// TestUncachedExcludesCachedTokens pins the difference between the providers:
// without it, OpenAI's cached tokens would be billed twice.
func TestUncachedExcludesCachedTokens(t *testing.T) {
	const usage = `{"usage":{"input_tokens":100,"output_tokens":5,"cache_read_input_tokens":70,"input_tokens_details":{"cached_tokens":70,"cache_write_tokens":10}}}`

	a := parseString(usage, ProviderAnthropic)
	wantCount(t, "anthropic Uncached", a.Uncached, 100)
	wantCount(t, "anthropic CacheRead", a.CacheRead, 70)

	o := parseString(usage, ProviderOpenAI)
	wantCount(t, "openai Uncached", o.Uncached, 20)
	wantCount(t, "openai CacheRead", o.CacheRead, 70)
	wantCount(t, "openai CacheWrite", o.CacheWrite, 10)
}

func TestOpenAIInputWithoutACachedCountIsUnknown(t *testing.T) {
	for _, usage := range []string{
		`{"usage":{"input_tokens":100,"output_tokens":5}}`,
		`{"usage":{"input_tokens":100,"output_tokens":5,"input_tokens_details":{}}}`,
		`{"usage":{"input_tokens":100,"output_tokens":5,"input_tokens_details":{"cached_tokens":null}}}`,
		`{"usage":{"input_tokens":10,"output_tokens":5,"input_tokens_details":{"cached_tokens":70}}}`,
	} {
		r := parseString(usage, ProviderOpenAI)
		if r.Uncached != nil {
			t.Errorf("%s: Uncached = %d, want unknown", usage, *r.Uncached)
		}
		wantCount(t, "Output", r.Output, 5)
	}
}

func TestMistypedCountIsNotAZero(t *testing.T) {
	r := parseString(`{"usage":{"input_tokens":"12","output_tokens":3}}`, ProviderAnthropic)
	if r.Uncached != nil {
		t.Errorf("Uncached = %d, want unknown", *r.Uncached)
	}
	if !slices.Contains(r.Flags, FlagMalformed) {
		t.Errorf("flags = %v", r.Flags)
	}
}

func TestCacheWriteTotalComesFromItsSplit(t *testing.T) {
	r := parseString(`{"usage":{"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":4}}}`, ProviderAnthropic)
	wantCount(t, "CacheWrite", r.CacheWrite, 7)

	r = parseString(`{"usage":{"cache_creation":{"ephemeral_5m_input_tokens":3}}}`, ProviderAnthropic)
	wantCount(t, "CacheWrite5m", r.CacheWrite5m, 3)
	if r.CacheWrite != nil {
		t.Errorf("half a split can't give a total, got %d", *r.CacheWrite)
	}
}

func TestStreamReportsAreMerged(t *testing.T) {
	body := `data: {"type":"message_start","message":{"model":"m","usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":null}}}

data: {"type":"message_delta","usage":{"input_tokens":0,"output_tokens":42,"cache_read_input_tokens":9}}

data: {"type":"message_delta","usage":{"output_tokens":40}}

data: {"type":"message_stop"}
`
	r := parseString(body, ProviderAnthropic)
	wantCount(t, "Uncached", r.Uncached, 10)
	wantCount(t, "Output", r.Output, 42)
	wantCount(t, "CacheRead", r.CacheRead, 9)
	if r.Model != "m" || !r.Stream || len(r.Flags) != 0 {
		t.Errorf("got %+v", r)
	}
}

func TestRequestedModel(t *testing.T) {
	tests := []struct{ body, want string }{
		{`{"model":"m","messages":[]}`, "m"},
		{`{"stream":true,"metadata":{"model":"nested"},"model":"m"}`, "m"},
		{`{"metadata":{"model":"nested"}}`, ""},
		{`{"model":7}`, ""},
		{`{"model":null}`, ""},
		{`{"model"`, ""},
		{`[{"model":"m"}]`, ""},
		{``, ""},
		{`{"messages":["` + strings.Repeat("x", maxModelScan) + `"],"model":"m"}`, ""},
		{`{"model":"m","messages":["` + strings.Repeat("x", maxModelScan) + `"]}`, "m"},
	}
	for _, tt := range tests {
		if got := RequestedModel([]byte(tt.body)); got != tt.want {
			t.Errorf("RequestedModel(%.40s) = %q, want %q", tt.body, got, tt.want)
		}
	}
}

func TestCRLFStream(t *testing.T) {
	r := parseString("event: message_delta\r\ndata: {\"usage\":{\"output_tokens\":2}}\r\n\r\ndata: {\"type\":\"message_stop\"}\r\n\r\n", ProviderAnthropic)
	wantCount(t, "Output", r.Output, 2)
	if len(r.Flags) != 0 {
		t.Errorf("flags = %v", r.Flags)
	}
}

func TestStringMessageFieldIsNotMalformed(t *testing.T) {
	r := parseString(`data: {"type":"error","code":"x","message":"overloaded"}
`+"\n"+`data: {"type":"response.completed","response":{"usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":0},"output_tokens":1}}}
`, ProviderOpenAI)
	if slices.Contains(r.Flags, FlagMalformed) {
		t.Errorf("flags = %v", r.Flags)
	}
}

func TestFailedCallsAreNotRead(t *testing.T) {
	for _, status := range []int{0, 301, 404, 429, 500} {
		r := Parse(strings.NewReader(`{"usage":{"input_tokens":1}}`), ProviderAnthropic, status)
		if r.Tokens != (Tokens{}) || !slices.Equal(r.Flags, []string{FlagNoUsage}) {
			t.Errorf("status %d: got %+v", status, r)
		}
	}
}

func TestOversizedBodyIsFlagged(t *testing.T) {
	body := `{"usage":{"output_tokens":1},"pad":"` + strings.Repeat("x", maxBodyBytes) + `"}`
	r := parseString(body, ProviderAnthropic)
	if !slices.Contains(r.Flags, FlagMalformed) {
		t.Errorf("flags = %v", r.Flags)
	}
}

func TestLongStreamFramesAreRead(t *testing.T) {
	line := `data: {"type":"response.completed","pad":"` + strings.Repeat("x", 1<<20) + `","response":{"usage":{"output_tokens":3}}}`
	r := parseString(line+"\n", ProviderOpenAI)
	wantCount(t, "Output", r.Output, 3)
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

type panickingReader struct{}

func (panickingReader) Read([]byte) (int, error) { panic("boom") }

func TestParseFailsOpen(t *testing.T) {
	stream := []byte(`event: message_start
data: {"type":"message_start","message":{"model":"m","usage":{"input_tokens":10}}}

data: {"type":"message_stop"}
`)
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	zw.Write(stream)
	zw.Close()

	bodies := [][]byte{stream, zipped.Bytes()}
	for _, body := range bodies {
		// Every prefix, as a stream cut at any byte would be.
		for i := range body {
			Parse(bytes.NewReader(body[:i]), ProviderAnthropic, 200)
		}
		// Every byte corrupted, as a dropped write can leave it.
		for i := range body {
			bad := bytes.Clone(body)
			bad[i] ^= 0xff
			Parse(bytes.NewReader(bad), ProviderOpenAI, 200)
		}
	}

	for _, body := range []string{"", " ", "null", "[]", "[1,2]", "12", `"x"`, "{", "data:", "data: [", "data: null\n", `{"usage":[]}`, `{"usage":{"input_tokens":1.5}}`, `{"message":{"usage":7}}`, "\x1f\x8b", "\x1f\x8bjunk"} {
		for _, provider := range []string{ProviderAnthropic, ProviderOpenAI, ""} {
			r := parseString(body, provider)
			if !slices.Contains(r.Flags, FlagNoUsage) {
				t.Errorf("Parse(%q): flags = %v, want no_usage", body, r.Flags)
			}
		}
	}

	if r := Parse(failingReader{errors.New("disk gone")}, ProviderAnthropic, 200); !slices.Contains(r.Flags, FlagMalformed) {
		t.Errorf("failed read: flags = %v", r.Flags)
	}
	if r := Parse(failingReader{io.ErrUnexpectedEOF}, ProviderAnthropic, 200); !slices.Contains(r.Flags, FlagIncomplete) {
		t.Errorf("short read: flags = %v", r.Flags)
	}
	if r := Parse(panickingReader{}, ProviderAnthropic, 200); !slices.Contains(r.Flags, FlagMalformed) {
		t.Errorf("panic: flags = %v", r.Flags)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"usage":{"input_tokens":1}}`))
	f.Add([]byte("data: {\"type\":\"message_stop\"}\n\n"))
	f.Add([]byte("\x1f\x8b\x08\x00"))
	f.Fuzz(func(t *testing.T, body []byte) {
		Parse(bytes.NewReader(body), ProviderAnthropic, 200)
		Parse(bytes.NewReader(body), ProviderOpenAI, 200)
	})
}
