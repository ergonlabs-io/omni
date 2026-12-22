package relay

import (
	"errors"
	"fmt"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"net"
	"net/netip"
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
	// signed allow-list here, and only from the senders it names. Off, a
	// device with no list takes envelopes from anyone; one with a list still takes
	// them only from the senders it names.
	RequireAllowLists bool `toml:"require_allow_lists"`
	// MaxAllowLists caps the allow-lists the relay holds, and MaxAllowSenders the
	// senders one list may name.
	MaxAllowLists   int `toml:"max_allow_lists"`
	MaxAllowSenders int `toml:"max_allow_senders"`
	// MaxAllowListsPerSource caps the allow-lists last published from one network
	// address, so that throwaway keys from one address can't fill max_allow_lists.
	MaxAllowListsPerSource int `toml:"max_allow_lists_per_source"`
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
	// MaxConnectionsPerSource caps the open connections from one network address
	// (see MaxMailboxesPerSource), signed in or not. Keys cost nothing, so without
	// it one address could hold every connection.
	MaxConnectionsPerSource int `toml:"max_connections_per_source"`

	// MaxOutboundBytes and MaxOutboundEntries cap what one sending device has
	// waiting, for every recipient together.
	MaxOutboundBytes   int64 `toml:"max_outbound_bytes"`
	MaxOutboundEntries int   `toml:"max_outbound_entries"`
	// MaxSourceBytes and MaxSourceEntries cap what was sent from one network
	// address and still waits, however many keys sent it. Bytes count the delivery
	// records those envelopes left too, TombstoneCost each. The source isn't
	// written to disk, so after a restart what was already queued counts only
	// against the other caps.
	MaxSourceBytes   int64 `toml:"max_source_bytes"`
	MaxSourceEntries int   `toml:"max_source_entries"`

	// MailboxTTL is how long a pairing mailbox lasts from when it is opened.
	MailboxTTL Duration `toml:"mailbox_ttl"`
	// MailboxMaxBytes caps what a mailbox holds, and MailboxMaxMessages how many
	// messages.
	MailboxMaxBytes    int `toml:"mailbox_max_bytes"`
	MailboxMaxMessages int `toml:"mailbox_max_messages"`
	// MaxMailboxes caps open mailboxes on the relay.
	MaxMailboxes int `toml:"max_mailboxes"`
	// MaxMailboxesPerDevice caps the mailboxes one device has a side of.
	MaxMailboxesPerDevice int `toml:"max_mailboxes_per_device"`
	// MaxMailboxesPerSource caps the mailboxes open from one network address (an
	// IPv4 address, or an IPv6 prefix of IPv6SourcePrefix bits), however many keys
	// it signs in with.
	MaxMailboxesPerSource int `toml:"max_mailboxes_per_source"`
	// ClientIPHeader names the header, like X-Forwarded-For, that a proxy in front
	// of the relay puts the client's address in. It is read only on connections
	// from TrustedProxies. Read right to left, the first address that isn't a
	// trusted proxy is the client's. Empty, the connection's own address is the
	// source.
	ClientIPHeader string `toml:"client_ip_header"`
	// TrustedProxies are the addresses or CIDR ranges, like "10.42.0.0/16", whose
	// connections may say in ClientIPHeader whom they carry. Anyone else's header
	// is ignored, or any client could pick its own source. The default is
	// loopback: a proxy on this machine.
	TrustedProxies []string `toml:"trusted_proxies"`
	// IPv6SourcePrefix is how many leading bits of an IPv6 address make one
	// network address for the per-source caps. One customer is usually given a
	// whole /48 or /56, and a /48 is easy to come by, so counting each /64 apart
	// would hand one person thousands of sources.
	IPv6SourcePrefix int `toml:"ipv6_source_prefix"`

	// SourceRatePerSecond and SourceRateBurst limit what everyone at one network
	// address does together: connections opened, envelopes, mailbox messages and
	// allow-lists sent. The per-device rate alone is no limit, as keys are free.
	SourceRatePerSecond float64 `toml:"source_rate_per_second"`
	SourceRateBurst     int     `toml:"source_rate_burst"`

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
		// Per source, about a sixtieth of the global cap or less: it takes
		// many addresses to fill one, and a household or small office behind one
		// address still fits. An organization's relay with many devices behind one
		// address raises them.
		MaxConnectionsPerSource: 64,
		MaxOutboundBytes:        64 << 20,
		MaxOutboundEntries:      16384,
		MaxSourceBytes:          64 << 20,
		MaxSourceEntries:        65536,
		MaxAllowListsPerSource:  64,
		MaxMailboxesPerDevice:   8,
		TrustedProxies:          []string{"127.0.0.0/8", "::1/128"},
		IPv6SourcePrefix:        48,
		SourceRatePerSecond:     200,
		SourceRateBurst:         1000,
		MailboxTTL:              Duration(10 * time.Minute),
		MailboxMaxBytes:         64 << 10,
		MailboxMaxMessages:      32,
		MaxMailboxes:            10000,
		SweepInterval:           Duration(time.Minute),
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
	if c.MaxMailboxesPerSource < 1 || c.MaxMailboxesPerDevice < 1 || c.MaxConnectionsPerSource < 1 ||
		c.MaxAllowListsPerSource < 1 || c.MaxOutboundBytes < 1 || c.MaxOutboundEntries < 1 ||
		c.MaxSourceBytes < 1 || c.MaxSourceEntries < 1 {
		bad("the per-source and per-device caps must be positive")
	}
	if c.SourceRatePerSecond <= 0 || c.SourceRateBurst < 1 {
		bad("source_rate_per_second and source_rate_burst must be positive")
	}
	if c.ClientIPHeader != "" && !validHeaderName(c.ClientIPHeader) {
		bad("client_ip_header %q isn't a header name", c.ClientIPHeader)
	}
	if c.IPv6SourcePrefix < 32 || c.IPv6SourcePrefix > 64 {
		bad("ipv6_source_prefix must be between 32 and 64")
	}
	if _, err := parseTrusted(c.TrustedProxies); err != nil {
		bad("trusted_proxies: %v", err)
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

// fitted is c with each per-source and per-device cap brought within the caps
// around it, so that an operator who lowers a global cap, or raises one sender's,
// needn't lower or raise its shares too. A share over its whole would be no cap,
// and one under a part it holds would refuse what that part allows.
func (c Config) fitted() Config {
	c.MaxConnectionsPerSource = min(c.MaxConnectionsPerSource, c.MaxConnections)
	c.MaxAllowListsPerSource = min(c.MaxAllowListsPerSource, c.MaxAllowLists)
	c.MaxMailboxesPerSource = min(c.MaxMailboxesPerSource, c.MaxMailboxes)
	c.MaxMailboxesPerDevice = min(c.MaxMailboxesPerDevice, c.MaxMailboxesPerSource)
	c.MaxOutboundBytes = min(max(c.MaxOutboundBytes, c.MaxSenderBytes), c.MaxStoreBytes)
	c.MaxOutboundEntries = max(c.MaxOutboundEntries, c.MaxSenderEntries)
	c.MaxSourceBytes = min(max(c.MaxSourceBytes, c.MaxOutboundBytes), c.MaxStoreBytes)
	c.MaxSourceEntries = max(c.MaxSourceEntries, c.MaxOutboundEntries)
	c.SourceRatePerSecond = max(c.SourceRatePerSecond, c.RatePerSecond)
	c.SourceRateBurst = max(c.SourceRateBurst, c.RateBurst)
	return c
}

// parseTrusted reads trusted_proxies: CIDR ranges, or single addresses.
func parseTrusted(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		s = strings.TrimSpace(s)
		if p, err := netip.ParsePrefix(s); err == nil {
			if a := p.Addr(); a.Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(a.Unmap(), p.Bits()-96)
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" {
			return nil, fmt.Errorf("%q is neither an address nor a CIDR range", s)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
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
