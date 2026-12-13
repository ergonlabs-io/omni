package tools

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// minSecretValue is the shortest value worth looking for: anything shorter turns
	// up in ordinary text by chance.
	minSecretValue = 8
	// maxRotatedValues is how many values added later a daemon keeps. A helper's key
	// lasts minutes, and text can hold an old one for about that long.
	maxRotatedValues = 256
	// minPartialValue is the least of a value that dropPartial looks for, as less of
	// one is no use to anybody and turns up by chance.
	minPartialValue = 4
)

// Secrets is what a daemon knows to be secret by value: the credentials in its
// environment, and whatever is added, which is the credentials file and each key an
// api_key_helper prints. A redactor reads it for every line, so a key that arrives
// while a command is running is caught in that command's output too.
//
// These values go nowhere from here. Nothing here logs one, and every method hands back
// text with them taken out. A nil Secrets is the daemon's environment as it is now.
type Secrets struct {
	mu      sync.Mutex
	fixed   []string
	rotated []string // oldest first

	values atomic.Pointer[knownValues]
}

// knownValues is one state of a Secrets. It doesn't change once it is made.
type knownValues struct {
	values   []string // longest first, so that no value is left half replaced
	replacer *strings.Replacer
}

// NewSecrets looks through an environment for the values of variables named like
// credentials.
func NewSecrets(environ []string) *Secrets {
	s := &Secrets{}
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if ok && len(value) >= minSecretValue && secretName.MatchString(name) && !secretWhere.MatchString(name) {
			s.fixed = append(s.fixed, value)
		}
	}
	s.publish()
	return s
}

// Add says these values are secret. A value that was already known counts as new, so
// that one still in use isn't the next to go.
func (s *Secrets) Add(values ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	added := false
	for _, v := range values {
		if len(v) < minSecretValue || slices.Contains(s.fixed, v) {
			continue
		}
		if i := slices.Index(s.rotated, v); i >= 0 {
			s.rotated = slices.Delete(s.rotated, i, i+1)
		} else {
			added = true
		}
		s.rotated = append(s.rotated, v)
	}
	if over := len(s.rotated) - maxRotatedValues; over > 0 {
		s.rotated = slices.Delete(s.rotated, 0, over)
	}
	if added {
		s.publish()
	}
}

// publish makes the values current. The caller has the lock, or the only reference.
func (s *Secrets) publish() {
	values := slices.Concat(s.fixed, s.rotated)
	forms := slices.Clone(values)
	for _, v := range values {
		forms = append(forms, encodedForms(v)...)
	}
	byLength := func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) }
	slices.SortFunc(values, byLength)
	slices.SortFunc(forms, byLength)
	pairs := make([]string, 0, 2*len(forms))
	for _, v := range slices.Compact(forms) {
		pairs = append(pairs, v, redacted)
	}
	s.values.Store(&knownValues{values: slices.Compact(values), replacer: strings.NewReplacer(pairs...)})
}

// encodedForms are how a value reads inside JSON, if that isn't as it is.
func encodedForms(v string) []string {
	var forms []string
	for _, escapeHTML := range []bool{true, false} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(escapeHTML)
		if enc.Encode(v) != nil {
			continue
		}
		if form := strings.Trim(strings.TrimSpace(b.String()), `"`); form != v {
			forms = append(forms, form)
		}
	}
	return forms
}

func (s *Secrets) current() *Secrets {
	if s != nil {
		return s
	}
	return NewSecrets(environSecrets())
}

func (s *Secrets) replace(text string) string {
	return s.values.Load().replacer.Replace(text)
}

// output is a redactor for text nobody edits from: every pattern applies.
func (s *Secrets) output() *redactor { return &redactor{known: s.current()} }

// FileLines returns what takes secrets out of a file, a line at a time and in order,
// for a line without its ending. It is for text a model goes on to edit, which it can
// only do by copying it, so it takes out what is known to be secret and leaves anything
// that may be code: values, private keys and the shapes of credentials go, and the
// patterns for an assignment only apply to a file named like one holding secrets.
// paths are every name the file goes by, the one it was asked for and where the open
// file really is: if any is named like a secrets file, the patterns apply.
func (s *Secrets) FileLines(paths ...string) func(string) string {
	exact := true
	for _, p := range paths {
		if p != "" && secretFile(p) {
			exact = false
		}
	}
	return (&redactor{known: s.current(), exact: exact}).fileLine
}

// Patch takes secrets out of a file's diff, as FileLines would out of the file.
func (s *Secrets) Patch(path, patch string) string {
	hide := s.FileLines(path)
	var b strings.Builder
	for _, line := range strings.SplitAfter(patch, "\n") {
		if line != "" {
			b.WriteString(hide(strings.TrimSuffix(line, "\n")) + "\n")
		}
	}
	return b.String()
}

// dropPartial cuts off what could be the start of a value, from text that was itself
// cut short: too little of a secret to match anything is still some of it.
func (s *Secrets) dropPartial(text string) string {
	for _, v := range s.values.Load().values {
		for n := min(len(v)-1, len(text)); n >= minPartialValue; n-- {
			if strings.HasSuffix(text, v[:n]) {
				return text[:len(text)-n]
			}
		}
	}
	return text
}

// Redact takes secrets out of text that nobody will edit from, as a command's output
// has: every value omni knows and everything shaped like a credential. It is for
// whatever leaves the machine in words, such as an audit event.
func (s *Secrets) Redact(text string) string {
	r := s.output()
	var b strings.Builder
	for _, line := range strings.SplitAfter(text, "\n") {
		b.WriteString(r.line(line))
	}
	return b.String()
}
