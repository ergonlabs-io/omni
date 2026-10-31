package auth

import (
	"fmt"
	"io"
	"log/slog"
)

const redacted = "[secret]"

// Secret holds a credential and won't say what it is. The one way to the value is
// Reveal, and everything else that a program uses to turn a value into text gets a
// placeholder: fmt in any verb, JSON, a log. It holds a pointer so that a printer
// which skips methods, as fmt does for unexported fields, finds only an address.
type Secret struct{ p *string }

// NewSecret wraps a value. An empty one is the zero Secret.
func NewSecret(value string) Secret {
	if value == "" {
		return Secret{}
	}
	return Secret{&value}
}

// Reveal returns the value. Every caller is a place where a credential leaves this
// package, so there are few of them.
func (s Secret) Reveal() string {
	if s.p == nil {
		return ""
	}
	return *s.p
}

func (s Secret) Empty() bool    { return s.p == nil }
func (Secret) String() string   { return redacted }
func (Secret) GoString() string { return redacted }

func (Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted) }

func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
func (Secret) LogValue() slog.Value         { return slog.StringValue(redacted) }
