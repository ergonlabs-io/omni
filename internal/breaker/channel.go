package breaker

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	DefaultMessageHops     = 32
	DefaultChannelMessages = 1000
	DefaultChannelTokens   = 1000000
	MessageLoopRounds      = 5
	MessageLoopWindow      = 10 * time.Minute
)

// ChannelID names the same channel in both directions. Topics cannot split its budget.
func ChannelID(a, b string) string {
	if a > b {
		a, b = b, a
	}
	sum := sha256.Sum256([]byte(a + "\x00" + b))
	return "channel-" + hex.EncodeToString(sum[:16])
}

// ChannelEntry is the channel's durable audit log. An admission reserves its budget
// before delivery; a failed write to the recipient does not refund that reservation.
// Refusals and clearances remain here too, and spend no budget.
type ChannelEntry struct {
	At     time.Time       `json:"at"`
	From   string          `json:"from"`
	To     string          `json:"to"`
	ID     string          `json:"id"`
	Hop    int64           `json:"hop"`
	Text   string          `json:"text,omitempty"`
	Body   json.RawMessage `json:"body,omitempty"`
	Tokens int64           `json:"tokens,omitempty"`
	Notice string          `json:"notice,omitempty"`
}

// ChannelLog reads the audit log, failing closed on damaged or incomplete records.
// The daemon serializes its reads and appends with peer admissions.
func (s *Store) ChannelLog(id string) ([]ChannelEntry, error) {
	f, err := os.Open(s.file(id, ".channel.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var entries []ChannelEntry
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 4096), 1<<20)
	for scan.Scan() {
		var e ChannelEntry
		if err := json.Unmarshal(scan.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("channel log: %w", err)
		}
		entries = append(entries, e)
	}
	return entries, scan.Err()
}

func (s *Store) AppendChannel(id string, e ChannelEntry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.file(id, ".channel.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	return errors.Join(werr, f.Sync(), f.Close())
}

var messageTimestamp = regexp.MustCompile(`\b\d{4}-\d\d-\d\d[Tt ]\d\d:\d\d:\d\d(?:\.\d+)?(?:[Zz]|[+-]\d\d:\d\d)?\b|\b\d\d:\d\d:\d\d(?:\.\d+)?\b`)

// Labelled fields also cover epoch timestamps and opaque IDs in JSON or plain text.
var messageStampField = regexp.MustCompile(`(?i)\b(?:timestamp|time|created_?at|sent_?at)["']?\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^\s,;}\]]+)`)
var messageID = regexp.MustCompile(`(?i)\b(?:message_?id|request_?id|id)["']?\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^\s,;}\]]+)|\b(?:(?:msg|message|req|request|ses|session|call|toolu|item)[_-][a-z0-9_-]+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{16,})\b`)

func messageFingerprint(text string) string {
	text = messageStampField.ReplaceAllString(strings.ToLower(text), "<time>")
	text = messageTimestamp.ReplaceAllString(text, "<time>")
	text = messageID.ReplaceAllString(text, "<id>")
	return strings.Join(strings.Fields(text), " ")
}

// MessageLoop detects an alternating exchange whose two sides each repeat their
// own words for five round trips. Intervening substantive progress breaks the run.
func MessageLoop(history []ChannelEntry, next ChannelEntry, cleared time.Time, rounds int64) bool {
	want := map[string]string{next.From: messageFingerprint(next.Text)}
	if want[next.From] == "" {
		return false
	}
	last := next.From
	n := int64(1)
	for i := len(history) - 1; i >= 0 && n < 2*rounds; i-- {
		e := history[i]
		if e.Notice != "" {
			continue
		}
		if e.At.Before(next.At.Add(-MessageLoopWindow)) || !e.At.After(cleared) {
			break
		}
		if e.From == last {
			break
		}
		fp := messageFingerprint(e.Text)
		if fp == "" {
			break
		}
		if w, ok := want[e.From]; ok && w != fp {
			break
		}
		want[e.From] = fp
		last = e.From
		n++
	}
	return n >= 2*rounds
}
