package relay

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
)

func TestHeaderRoundTrip(t *testing.T) {
	encLen, ok := EncLen(SuiteHybrid)
	if !ok || encLen != 1120 {
		t.Fatalf("suite 0x0002 enc is %d (%v), want 1120", encLen, ok)
	}
	h := Header{Version: 1, Suite: SuiteHybrid, Expires: 0x01020304, Enc: make([]byte, encLen)}
	for i := range h.To {
		h.To[i] = byte(i + 1)
		h.RelayID[i] = byte(0xa0 + i)
	}
	for i := range h.ToKeyID {
		h.ToKeyID[i] = byte(0x10 + i)
	}
	for i := range h.Enc {
		h.Enc[i] = byte(i)
	}
	b := AppendHeader(nil, h)
	if FixedHeaderLen != 47 || len(b) != 47+1120 || h.Len() != len(b) || MaxHeaderLen != len(b) {
		t.Fatalf("header is %d bytes (Len %d, max %d), want 47+1120", len(b), h.Len(), MaxHeaderLen)
	}
	if MinEnvelopeLen != 47+1120+16 {
		t.Fatalf("MinEnvelopeLen %d", MinEnvelopeLen)
	}
	// The layout, byte for byte: version, suite, to, to_key_id, relay_id, expires, enc.
	if b[0] != 1 || b[1] != 0 || b[2] != 2 || b[3] != 1 || b[19] != 0x10 || b[27] != 0xa0 ||
		b[43] != 1 || b[46] != 4 || b[47] != 0 || b[48] != 1 || b[47+1119] != byte(1119%256) {
		t.Fatalf("layout wrong: %x", b[:64])
	}
	env := append(b, make([]byte, MinCiphertext)...)
	got, err := ParseHeader(env)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != h.Version || got.Suite != h.Suite || got.To != h.To || got.ToKeyID != h.ToKeyID ||
		got.RelayID != h.RelayID || got.Expires != h.Expires || !bytes.Equal(got.Enc, h.Enc) {
		t.Fatalf("got %+v, want %+v", got, h)
	}
	// Enc can't be appended to over the ciphertext.
	if cap(got.Enc) != encLen {
		t.Fatalf("enc cap %d", cap(got.Enc))
	}
}

func TestParseHeaderRefuses(t *testing.T) {
	good := func() []byte {
		h := Header{Version: 1, Suite: SuiteHybrid, To: ID{1}, RelayID: ID{2}, Expires: 1, Enc: make([]byte, 1120)}
		return append(AppendHeader(nil, h), make([]byte, MinCiphertext)...)
	}
	if _, err := ParseHeader(good()); err != nil {
		t.Fatalf("good envelope refused: %v", err)
	}
	tests := map[string]func([]byte) []byte{
		"no tag":          func(b []byte) []byte { return b[:MinEnvelopeLen-1] },
		"enc cut short":   func(b []byte) []byte { return b[:FixedHeaderLen+32+MinCiphertext] },
		"fixed part only": func(b []byte) []byte { return b[:FixedHeaderLen-1] },
		"version 0":       func(b []byte) []byte { b[0] = 0; return b },
		"version 128":     func(b []byte) []byte { b[0] = 128; return b }, // a new header
		"suite 1":         func(b []byte) []byte { b[2] = 1; return b },
		"suite 3":         func(b []byte) []byte { b[2] = 3; return b },
		"suite 0x0102":    func(b []byte) []byte { b[1] = 1; return b },
		"no to":           func(b []byte) []byte { b[3] = 0; return b },
		"no relay id":     func(b []byte) []byte { b[27] = 0; return b },
	}
	for name, edit := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseHeader(edit(good())); !errors.Is(err, ErrMalformed) {
				t.Fatalf("got %v, want ErrMalformed", err)
			}
		})
	}
}

func TestDeviceID(t *testing.T) {
	pub := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	sum := sha256.Sum256(pub)
	if id := DeviceID(pub); string(id[:]) != string(sum[:16]) {
		t.Fatalf("device id %s isn't the first 16 bytes of the key's SHA-256", id)
	}
	id, err := ParseID(DeviceID(pub).String())
	if err != nil || id != DeviceID(pub) {
		t.Fatalf("ParseID: %s %v", id, err)
	}
}

func TestConfigValidate(t *testing.T) {
	base := func() Config {
		c := DefaultConfig()
		c.Origin = "wss://relay.example.com"
		c.DataDir = "/data"
		c.TLSCert, c.TLSKey = "cert.pem", "key.pem"
		return c
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("good config refused: %v", err)
	}
	if DefaultConfig().Retention.D() != DefaultRetention || DefaultRetention.Hours() != 7*24 {
		t.Fatal("default retention isn't seven days")
	}
	tests := map[string]struct {
		edit func(*Config)
		want string
	}{
		"no tls":                  {func(c *Config) { c.TLSCert, c.TLSKey = "", "" }, "tls_cert"},
		"half tls":                {func(c *Config) { c.TLSKey = "" }, "go together"},
		"insecure off loopback":   {func(c *Config) { c.TLSCert, c.TLSKey, c.InsecureWS = "", "", true }, "loopback"},
		"insecure on all":         {func(c *Config) { c.TLSCert, c.TLSKey, c.InsecureWS, c.Listen = "", "", true, "0.0.0.0:80" }, "loopback"},
		"ws origin":               {func(c *Config) { c.Origin = "ws://relay.example.com" }, "plain ws"},
		"http origin":             {func(c *Config) { c.Origin = "https://relay.example.com" }, "want wss"},
		"no origin":               {func(c *Config) { c.Origin = "" }, "origin is required"},
		"no data dir":             {func(c *Config) { c.DataDir = "" }, "data_dir"},
		"zero retention":          {func(c *Config) { c.Retention = 0 }, "retention"},
		"queue under an envelope": {func(c *Config) { c.MaxQueueBytes = 10 }, "max_queue_bytes"},
		"tiny envelopes":          {func(c *Config) { c.MaxEnvelopeBytes = 10 }, "max_envelope_bytes"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			c := base()
			tt.edit(&c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want an error about %q", err, tt.want)
			}
		})
	}
	loop := base()
	loop.TLSCert, loop.TLSKey, loop.InsecureWS, loop.Listen, loop.Origin = "", "", true, "127.0.0.1:9000", "ws://127.0.0.1:9000"
	if err := loop.Validate(); err != nil {
		t.Fatalf("loopback test relay refused: %v", err)
	}
}

func TestDialRefusesPlainWS(t *testing.T) {
	for _, origin := range []string{"ws://relay.example.com", "http://127.0.0.1:1", "ws://10.0.0.1:80"} {
		if _, err := CheckOrigin(origin, true); err == nil {
			t.Errorf("%s allowed", origin)
		}
	}
	if _, err := CheckOrigin("ws://127.0.0.1:1", false); err == nil {
		t.Error("ws:// to loopback allowed without AllowInsecure")
	}
	if _, err := CheckOrigin("ws://127.0.0.1:1", true); err != nil {
		t.Error(err)
	}
}
