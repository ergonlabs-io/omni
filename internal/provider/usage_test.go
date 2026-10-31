package provider

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// bothPaths reads one response the way a recording is read and the way a native
// session reads it, and returns the two rows. done says the adapter finished it.
func bothPaths(t *testing.T, f family, provider string, raw []byte) (recorded, native ledger.Row, done bool) {
	t.Helper()
	call := ledger.Call{Provider: provider, Start: time.Now(), Status: 200}
	recorded = call.Row(ledger.Parse(bytes.NewReader(raw), provider, 200), nil)

	u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(raw)
	})
	events, err := run(t, newProvider(t, f, u.URL), `{"model":"m","stream":true}`)
	var usage *Usage
	var failure *Error
	switch {
	case err == nil:
		d := lastDone(t, events)
		usage, done = &d.Usage, true
	case errors.As(err, &failure):
		usage = failure.Usage
	default:
		t.Fatal(err)
	}
	if usage == nil {
		return recorded, ledger.Row{}, done
	}
	return recorded, call.UsageRow(usage.ModelUsage, nil), done
}

// tokens is a row's counts as text, since the fields themselves are pointers.
func tokens(t *testing.T, row ledger.Row) string {
	t.Helper()
	b, err := json.Marshal(row.Tokens)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// corpus lists every streamed response in the repo's fixtures, gunzipped, except
// Chat Completions, which no adapter speaks.
func corpus(t *testing.T) map[string][]byte {
	t.Helper()
	var files []string
	for _, pattern := range []string{
		"testdata/*.sse",
		"../replaybackend/testdata/*/*.response.*",
		"../ledger/testdata/recordings/*/*.response.*",
	} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, found...)
	}
	out := map[string][]byte{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
			z, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			raw, _ = io.ReadAll(z) // a damaged fixture gives what it has
		}
		if ledger.Parse(bytes.NewReader(raw), "", 200).Stream && !bytes.Contains(raw, []byte("chat.completion")) {
			out[file] = raw
		}
	}
	if len(out) < 8 {
		t.Fatalf("only %d streams in the corpus", len(out))
	}
	return out
}

// The rule itself: every stream we hold has to read the same both ways. A stream
// the adapter gave up on has read less, and has to say so.
func TestCorpusCountsTheSameOnBothPaths(t *testing.T) {
	families := map[bool]family{false: families[0], true: families[1]}
	prices := ledger.DefaultPrices()
	var finished, cut int
	for file, raw := range corpus(t) {
		t.Run(file, func(t *testing.T) {
			openai := bytes.Contains(raw, []byte("response.created"))
			name := ledger.ProviderAnthropic
			if openai {
				name = ledger.ProviderOpenAI
			}
			recorded, native, done := bothPaths(t, families[openai], name, raw)
			if !done {
				cut++
				if native.Provider != "" && !slices.Contains(native.Flags, ledger.FlagIncomplete) {
					t.Errorf("a cut stream reads as whole: %+v", native)
				}
				return
			}
			finished++
			if tokens(t, recorded) != tokens(t, native) {
				t.Errorf("tokens: recorded %s, native %s", tokens(t, recorded), tokens(t, native))
			}
			if recorded.Model != native.Model || recorded.Tier != native.Tier || recorded.InferenceGeo != native.InferenceGeo {
				t.Errorf("recorded %+v, native %+v", recorded, native)
			}
			if !slices.Equal(recorded.Flags, native.Flags) {
				t.Errorf("flags: recorded %v, native %v", recorded.Flags, native.Flags)
			}
			want, got := prices.Cost(recorded), prices.Cost(native)
			if fmt.Sprint(want.Flags) != fmt.Sprint(got.Flags) {
				t.Errorf("cost flags: recorded %v, native %v", want.Flags, got.Flags)
			}
		})
	}
	if finished == 0 || cut == 0 {
		t.Errorf("%d finished and %d cut: the corpus should hold both", finished, cut)
	}
}

func anthropicStream(startUsage, deltaUsage string) []byte {
	return []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-5-5\",\"usage\":" + startUsage + "}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":" + deltaUsage + "}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
}

// From the review: a later, smaller report must not take back an earlier count.
func TestUsageRulesAgreeOnALaterSmallerReport(t *testing.T) {
	raw := anthropicStream(`{"input_tokens":1200,"cache_read_input_tokens":98000,"output_tokens":1}`,
		`{"input_tokens":0,"cache_read_input_tokens":0,"output_tokens":340}`)
	recorded, native, _ := bothPaths(t, families[0], ledger.ProviderAnthropic, raw)
	if tokens(t, recorded) != tokens(t, native) {
		t.Fatalf("recorded %s, native %s", tokens(t, recorded), tokens(t, native))
	}
	wantInt(t, "uncached", native.Uncached, 1200)
	wantInt(t, "cache read", native.CacheRead, 98000)
	wantInt(t, "output", native.Output, 340)
}

// From the review: OpenAI's input count includes the cached share, so with no
// cached count the uncached share is unknown, on both paths.
func TestOpenAIWithoutDetailsIsUnknownNotAll(t *testing.T) {
	raw := []byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"model\":\"gpt-5.5\"}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":\"hi\"}\n\n" +
		"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"hi\"}]}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"model\":\"gpt-5.5\",\"usage\":{\"input_tokens\":5000,\"output_tokens\":10}}}\n\n")
	recorded, native, _ := bothPaths(t, families[1], ledger.ProviderOpenAI, raw)
	if recorded.Uncached != nil || native.Uncached != nil {
		t.Fatalf("recorded %+v, native %+v", recorded.Tokens, native.Tokens)
	}
}

// From the review: this stream priced at $0.8808 recorded and $0.2904 native.
// Fast mode and an hour's cache write are both what the native path lost.
func TestNativeUsagePricesLikeARecordedCall(t *testing.T) {
	raw := anthropicStream(`{"input_tokens":100,"cache_creation_input_tokens":50000,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":50000},"cache_read_input_tokens":0,"output_tokens":1,"speed":"fast","service_tier":"standard"}`,
		`{"output_tokens":2000}`)
	recorded, native, _ := bothPaths(t, families[0], ledger.ProviderAnthropic, raw)
	prices := ledger.DefaultPrices()
	for name, row := range map[string]ledger.Row{"recorded": recorded, "native": native} {
		c := prices.Cost(row)
		if c.Effective == nil || fmt.Sprintf("%.4f", *c.Effective) != "0.8808" || len(c.Flags) != 0 {
			t.Errorf("%s: %+v (%+v)", name, c, row)
		}
	}
}

// The tier used to differ too: a later report of another speed took fast mode
// away from the adapter and not from the ledger, and the adapter never read a
// service tier that sat beside usage instead of in it.
func TestTierReadsTheSameOnBothPaths(t *testing.T) {
	cases := map[string][]byte{
		"fast stays fast": anthropicStream(`{"input_tokens":1,"speed":"fast"}`, `{"output_tokens":2,"speed":"standard"}`),
		"tier beside usage": bytes.Replace(anthropicStream(`{"input_tokens":1}`, `{"output_tokens":2}`),
			[]byte(`"usage":{"input_tokens":1}`), []byte(`"service_tier":"batch","usage":{"input_tokens":1}`), 1),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			recorded, native, _ := bothPaths(t, families[0], ledger.ProviderAnthropic, raw)
			if recorded.Tier == "" || recorded.Tier != native.Tier {
				t.Fatalf("recorded %q, native %q", recorded.Tier, native.Tier)
			}
		})
	}
}

// A stream cut after its counts is priced as a floor on both paths, and a count
// the adapter can't read costs the frame on both, not the whole response.
func TestDamagedUsageReadsTheSameOnBothPaths(t *testing.T) {
	whole := anthropicStream(`{"input_tokens":100,"output_tokens":1}`, `{"output_tokens":20}`)
	cut := whole[:bytes.Index(whole, []byte("event: message_delta"))]
	_, native, done := bothPaths(t, families[0], ledger.ProviderAnthropic, cut)
	if done || !slices.Contains(native.Flags, ledger.FlagIncomplete) {
		t.Errorf("cut: done=%v %+v", done, native)
	}
	wantInt(t, "uncached", native.Uncached, 100)

	mistyped := []byte(strings.Replace(string(whole), `{"output_tokens":20}`, `{"output_tokens":"lots"}`, 1))
	recorded, native, done := bothPaths(t, families[0], ledger.ProviderAnthropic, mistyped)
	if !done || !slices.Equal(recorded.Flags, native.Flags) || tokens(t, recorded) != tokens(t, native) {
		t.Errorf("mistyped: done=%v recorded %+v, native %+v", done, recorded, native)
	}
}

// What a stream reports while it runs is what a failed attempt is charged.
func TestFailedStreamReportsItsContext(t *testing.T) {
	raw := anthropicStream(`{"input_tokens":100,"cache_read_input_tokens":40}`, `{"output_tokens":20}`)
	raw = raw[:bytes.Index(raw, []byte("event: message_delta"))]
	u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(raw) })
	_, err := run(t, newProvider(t, families[0], u.URL), anthropicBody)
	var failure *Error
	if !errors.As(err, &failure) || failure.Usage == nil {
		t.Fatalf("err = %v", err)
	}
	wantInt(t, "context", failure.Usage.ContextTokens, 140)
}
