package relay

import (
	"errors"
	"fmt"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is how a relay runs. A TOML file sets it, and flags set over the file.
type Config struct {
	// Listen is the address to listen on, like ":8443".
	Listen string `toml:"listen"`
	// Origin is this relay's public URL, like "wss://relay.example.com". Devices
	// sign it into every sign-in, so a signature made for one relay is no good at
	// another. It must be what devices dial.
	Origin string `toml:"origin"`
	// TLSCert and TLSKey are PEM files. Without them the relay serves plain ws://,
	// which it does only on a loopback address and with InsecureWS set.
	TLSCert string `toml:"tls_cert"`
	TLSKey  string `toml:"tls_key"`
	// InsecureWS allows plain ws:// on a loopback address, for tests and for a relay
	// behind a TLS-terminating proxy on the same machine.
	InsecureWS bool `toml:"insecure_ws"`
	// DataDir holds the offline queue. The relay makes it 0700 and its files 0600.
	DataDir string `toml:"data_dir"`

	// Retention is the longest the relay keeps an envelope nobody has picked up. An
	// envelope's own expiry can make that shorter, never longer.
	Retention Duration `toml:"retention"`
	// MaxEnvelopeBytes is the largest envelope the relay takes, header included.
	MaxEnvelopeBytes int `toml:"max_envelope_bytes"`
	// MaxQueueBytes caps what waits for any one device.
	MaxQueueBytes int64 `toml:"max_queue_bytes"`
	// MaxStoreBytes caps what waits for everyone together.
	MaxStoreBytes int64 `toml:"max_store_bytes"`
	// MaxQueueEntries caps how many envelopes wait for any one device, and,
	// separately, how many delivery records it keeps (past that the oldest go).
	// Delivery records count TombstoneCost bytes each against MaxStoreBytes only.
	MaxQueueEntries int `toml:"max_queue_entries"`

	// RequireAllowLists queues envelopes only for devices that have published a
	// signed allow-list here, and only from the senders it names (D34). Off, a
	// device with no list takes envelopes from anyone; one with a list still takes
	// them only from the senders it names.
	RequireAllowLists bool `toml:"require_allow_lists"`
	// MaxAllowLists caps the allow-lists the relay holds, and MaxAllowSenders the
	// senders one list may name.
	MaxAllowLists   int `toml:"max_allow_lists"`
	MaxAllowSenders int `toml:"max_allow_senders"`
	// MaxSenderBytes and MaxSenderEntries cap what one sender has waiting for one
	// device, so that one sender can't take a device's whole queue. While the
	// senders a device lists, times these, fit in MaxQueueBytes and
	// MaxQueueEntries, no sender's backlog keeps another's out.
	MaxSenderBytes   int64 `toml:"max_sender_bytes"`
	MaxSenderEntries int   `toml:"max_sender_entries"`
	// DedupWindow is how long the relay remembers an envelope it delivered, so that
	// the sender's retry isn't delivered again. The recipient drops a retry that
	// comes later as a replay, so this only saves it the work.
	DedupWindow Duration `toml:"dedup_window"`

	// RatePerSecond and RateBurst limit what each device sends: envelopes and
	// mailbox messages alike.
	RatePerSecond float64 `toml:"rate_per_second"`
	RateBurst     int     `toml:"rate_burst"`
	// AckRatePerSecond and AckBurst limit each device's acks. An ack over the
	// limit is refused and the envelope is delivered again later.
	AckRatePerSecond float64 `toml:"ack_rate_per_second"`
	AckBurst         int     `toml:"ack_burst"`

	// AuthTimeout is how long a new connection has to sign in.
	AuthTimeout Duration `toml:"auth_timeout"`
	// IdleTimeout closes a connection that has sent nothing, not even a ping, for
	// this long.
	IdleTimeout Duration `toml:"idle_timeout"`
	// MaxConnections caps open connections, signed in or not.
	MaxConnections int `toml:"max_connections"`

	// MailboxTTL is how long a pairing mailbox lasts from when it is opened.
	MailboxTTL Duration `toml:"mailbox_ttl"`
	// MailboxMaxBytes caps what a mailbox holds, and MailboxMaxMessages how many
	// messages.
	MailboxMaxBytes    int `toml:"mailbox_max_bytes"`
	MailboxMaxMessages int `toml:"mailbox_max_messages"`
	// MaxMailboxes caps open mailboxes on the relay.
	MaxMailboxes int `toml:"max_mailboxes"`
	// MaxMailboxesPerSource caps the mailboxes open from one network address (an
	// IPv4 address, or an IPv6 /64), however many keys it signs in with.
	MaxMailboxesPerSource int `toml:"max_mailboxes_per_source"`
	// ClientIPHeader names the header, like X-Forwarded-For, that a TLS-terminating
	// proxy on this machine puts the client's address in. It is read only on
	// connections from a loopback address, and its last address is taken. Empty,
	// the connection's own address is the source.
	ClientIPHeader string `toml:"client_ip_header"`

	// SweepInterval is how often expired envelopes and mailboxes are dropped.
	SweepInterval Duration `toml:"sweep_interval"`

	// OrgPolicy is a file holding the organization's signed policy, which the relay
	// hands any signed-in device that asks. The relay doesn't check it and needn't
	// be trusted with it: a device keeps it only if a key its org installed signed
	// it. It is read on each ask, so a new one goes out without a restart. Empty,
	// devices are told there is none.
	OrgPolicy string `toml:"org_policy"`
}

// Duration is a time.Duration that TOML spells like "168h".
type Duration time.Duration

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// D is d as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// DefaultRetention is seven days.
const DefaultRetention = 7 * 24 * time.Hour

// DefaultConfig is what a relay runs with when nothing says otherwise.
func DefaultConfig() Config {
	return Config{
		Listen:                ":8443",
		Retention:             Duration(DefaultRetention),
		MaxEnvelopeBytes:      peerproto.MaxEnvelope,
		MaxQueueBytes:         64 << 20,
		MaxStoreBytes:         4 << 30,
		RatePerSecond:         20,
		RateBurst:             100,
		MaxQueueEntries:       16384,
		RequireAllowLists:     true,
		MaxAllowLists:         20000,
		MaxAllowSenders:       256,
		MaxSenderBytes:        8 << 20,
		MaxSenderEntries:      2048,
		DedupWindow:           Duration(time.Hour),
		MaxMailboxesPerSource: 32,
		AckRatePerSecond:      100,
		AckBurst:              500,
		AuthTimeout:           Duration(10 * time.Second),
		IdleTimeout:           Duration(2 * time.Minute),
		MaxConnections:        10000,
		MailboxTTL:            Duration(10 * time.Minute),
		MailboxMaxBytes:       64 << 10,
		MailboxMaxMessages:    32,
		MaxMailboxes:          10000,
		SweepInterval:         Duration(time.Minute),
	}
}

// LoadConfigFile reads a TOML file over base. Keys it doesn't know are an error, so
// a misspelt limit isn't silently the default.
func LoadConfigFile(path string, base Config) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return base, err
	}
	cfg := base
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return base, fmt.Errorf("%s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return base, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	return cfg, nil
}

// Validate refuses a config the relay can't run safely with.
func (c Config) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if c.DataDir == "" {
		bad("data_dir is required")
	}
	u, err := url.Parse(c.Origin)
	switch {
	case c.Origin == "":
		bad("origin is required: the URL devices dial, like wss://relay.example.com")
	case err != nil || u.Host == "" || (u.Scheme != "wss" && u.Scheme != "ws") || u.User != nil || u.RawQuery != "" || u.Fragment != "":
		bad("origin %q: want wss://host[:port][/path]", c.Origin)
	case u.Scheme == "ws" && !c.InsecureWS:
		bad("origin %q is plain ws://: use wss://, or set insecure_ws for a loopback test relay", c.Origin)
	}
	tls := c.TLSCert != "" || c.TLSKey != ""
	if tls && (c.TLSCert == "" || c.TLSKey == "") {
		bad("tls_cert and tls_key go together")
	}
	if !tls {
		switch {
		case !c.InsecureWS:
			bad("no tls_cert and tls_key: the relay serves only wss://, unless insecure_ws is set for a loopback address")
		case !isLoopbackListen(c.Listen):
			bad("insecure_ws serves plain ws:// only on a loopback address, and %q isn't one", c.Listen)
		}
	}
	if c.Retention <= 0 {
		bad("retention must be positive")
	}
	if c.MaxEnvelopeBytes < MinEnvelopeLen || c.MaxEnvelopeBytes > 16<<20 {
		bad("max_envelope_bytes must be between %d and %d", MinEnvelopeLen, 16<<20)
	}
	if c.MaxQueueBytes < int64(c.MaxEnvelopeBytes) {
		bad("max_queue_bytes must hold at least one envelope of max_envelope_bytes")
	}
	if c.MaxStoreBytes < c.MaxQueueBytes {
		bad("max_store_bytes must be at least max_queue_bytes")
	}
	if c.RatePerSecond <= 0 || c.RateBurst < 1 {
		bad("rate_per_second and rate_burst must be positive")
	}
	if c.AckRatePerSecond <= 0 || c.AckBurst < 1 {
		bad("ack_rate_per_second and ack_burst must be positive")
	}
	if c.MaxQueueEntries < 1 {
		bad("max_queue_entries must be positive")
	}
	if c.MaxSenderBytes < int64(c.MaxEnvelopeBytes) || c.MaxSenderBytes > c.MaxQueueBytes {
		bad("max_sender_bytes must hold one envelope of max_envelope_bytes, and be at most max_queue_bytes")
	}
	if c.MaxSenderEntries < 1 || c.MaxSenderEntries > c.MaxQueueEntries {
		bad("max_sender_entries must be between 1 and max_queue_entries")
	}
	if c.DedupWindow <= 0 {
		bad("dedup_window must be positive")
	}
	if c.MaxAllowLists < 1 {
		bad("max_allow_lists must be positive")
	}
	if c.MaxAllowSenders < 1 || c.MaxAllowSenders > 4096 {
		bad("max_allow_senders must be between 1 and 4096")
	}
	if len(strings.TrimRight(c.Origin, "/")) > MaxAllowOrigin {
		bad("origin must be at most %d bytes", MaxAllowOrigin)
	}
	if c.MaxMailboxesPerSource < 1 {
		bad("max_mailboxes_per_source must be positive")
	}
	if c.ClientIPHeader != "" && !validHeaderName(c.ClientIPHeader) {
		bad("client_ip_header %q isn't a header name", c.ClientIPHeader)
	}
	if c.AuthTimeout <= 0 || c.IdleTimeout <= 0 || c.MailboxTTL <= 0 || c.SweepInterval <= 0 {
		bad("timeouts, mailbox_ttl and sweep_interval must be positive")
	}
	if c.MaxConnections < 1 || c.MaxMailboxes < 1 || c.MailboxMaxMessages < 1 {
		bad("max_connections, max_mailboxes and mailbox_max_messages must be positive")
	}
	if c.MailboxMaxBytes < 1 || c.MailboxMaxBytes > c.MaxEnvelopeBytes {
		bad("mailbox_max_bytes must be positive and at most max_envelope_bytes")
	}
	return errors.Join(errs...)
}

func validHeaderName(s string) bool {
	for _, r := range s {
		if !(r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return s != ""
}

// maxFrame is the largest message a signed-in device may send: an envelope, or an
// allow-list naming max_allow_senders.
func (c Config) maxFrame() int {
	return 1 + max(c.MaxEnvelopeBytes, AllowListLen(strings.TrimRight(c.Origin, "/"), c.MaxAllowSenders))
}

// isLoopbackListen reports whether addr only listens on a loopback address. An
// empty host listens everywhere, so it isn't.
func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	// ASCII only: EqualFold would take U+017F for s.
	if strings.ToLower(host) == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
