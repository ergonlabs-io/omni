package breaker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"time"
)

// varying are the top-level request fields that change from call to call, or from
// run to run, without the request asking anything different: who is asking, cache
// keys and a client's own metadata.
var varying = []string{"metadata", "user", "prompt_cache_key", "client_metadata", "safety_identifier", "stream_options"}

// billingHash is the hash Claude Code puts in its system prompt's billing line, which
// changes with every request.
var billingHash = regexp.MustCompile(`cch=[0-9A-Za-z]+`)

// fingerprint is what a request asks, with what changes on every call taken out. Two
// requests with one fingerprint ask a model the same thing. A body that isn't a JSON
// object is taken as it is. An empty body has no fingerprint, and is never a loop.
func fingerprint(body []byte) string {
	if len(bytes.TrimSpace(body)) == 0 {
		return ""
	}
	h := sha256.New()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		h.Write(billingHash.ReplaceAll(body, nil))
		return hex.EncodeToString(h.Sum(nil))
	}
	for _, k := range varying {
		delete(fields, k)
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write(billingHash.ReplaceAll(fields[k], nil))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// loopWatch remembers recent requests by fingerprint.
type loopWatch struct {
	recent []*sighting
}

type sighting struct {
	fp       string
	at       time.Time
	answered bool // the response was a success
}

// maxSightings bounds what is remembered. An agent sends far fewer than this in a
// LoopWindow, and a loop shows in the latest few.
const maxSightings = 512

// repeats is how many answered requests with this fingerprint went out in the window.
func (w *loopWatch) repeats(fp string, now time.Time) int {
	w.prune(now)
	n := 0
	for _, s := range w.recent {
		if s.fp == fp && s.answered {
			n++
		}
	}
	return n
}

// sent remembers a request going out.
func (w *loopWatch) sent(fp string, now time.Time) *sighting {
	if fp == "" {
		return nil
	}
	w.prune(now)
	s := &sighting{fp: fp, at: now}
	w.recent = append(w.recent, s)
	if len(w.recent) > maxSightings {
		w.recent = slices.Delete(w.recent, 0, len(w.recent)-maxSightings)
	}
	return s
}

func (w *loopWatch) prune(now time.Time) {
	i := 0
	for i < len(w.recent) && now.Sub(w.recent[i].at) > LoopWindow {
		i++
	}
	w.recent = slices.Delete(w.recent, 0, i)
}

func (w *loopWatch) reset() { w.recent = nil }
