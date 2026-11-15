// Command omni-relay carries sealed envelopes between omni devices that can't
// reach each other directly. Devices dial out to it; it never reads what they
// send. See docs/site, "Self-hosted relay".
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/relay"
)

// Set by the Makefile's ldflags.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "omni-relay:", err)
		}
		os.Exit(2)
	}
}

func run(ctx context.Context, args []string, stderr io.Writer) error {
	cfg, showVersion, err := parse(args, stderr)
	if err != nil {
		return err
	}
	if showVersion {
		fmt.Fprintf(stderr, "omni-relay %s (%s, %s)\n", version, commit, date)
		return nil
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv, err := relay.New(cfg, relay.WithLogger(log))
	if err != nil {
		return err
	}
	return srv.ListenAndServe(ctx)
}

// parse reads the config file, if -config names one, then sets each flag given on
// the command line over it.
func parse(args []string, stderr io.Writer) (relay.Config, bool, error) {
	def := relay.DefaultConfig()
	fs := flag.NewFlagSet("omni-relay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: omni-relay -origin wss://relay.example.com -data-dir DIR -tls-cert FILE -tls-key FILE [flags]")
		fs.PrintDefaults()
	}
	var (
		configPath  = fs.String("config", "", "TOML config file; flags given here override it")
		showVersion = fs.Bool("version", false, "print the version and exit")
		listen      = fs.String("listen", def.Listen, "address to listen on")
		origin      = fs.String("origin", "", "this relay's public URL, as devices dial it (wss://...)")
		tlsCert     = fs.String("tls-cert", "", "TLS certificate chain, PEM")
		tlsKey      = fs.String("tls-key", "", "TLS private key, PEM")
		insecureWS  = fs.Bool("insecure-ws", false, "serve plain ws:// (loopback addresses only)")
		dataDir     = fs.String("data-dir", "", "directory for the offline queue (made 0700)")
		retention   = fs.Duration("retention", def.Retention.D(), "longest an undelivered envelope is kept")
		maxEnv      = fs.Int("max-envelope-bytes", def.MaxEnvelopeBytes, "largest envelope accepted")
		maxQueue    = fs.Int64("max-queue-bytes", def.MaxQueueBytes, "most bytes queued for one device")
		maxStore    = fs.Int64("max-store-bytes", def.MaxStoreBytes, "most bytes queued in all")
		maxEntries  = fs.Int("max-queue-entries", def.MaxQueueEntries, "most envelopes queued for one device")
		rate        = fs.Float64("rate-per-second", def.RatePerSecond, "messages each device may send per second")
		burst       = fs.Int("rate-burst", def.RateBurst, "messages each device may send in a burst")
		authTimeout = fs.Duration("auth-timeout", def.AuthTimeout.D(), "time a connection has to sign in")
		idleTimeout = fs.Duration("idle-timeout", def.IdleTimeout.D(), "close a connection silent this long")
		maxConns    = fs.Int("max-connections", def.MaxConnections, "most open connections")
		mailboxTTL  = fs.Duration("mailbox-ttl", def.MailboxTTL.D(), "how long a pairing mailbox lasts")

		requireAllow   = fs.Bool("require-allow-lists", def.RequireAllowLists, "queue only for devices that published an allow-list, from senders it names")
		maxSenderBytes = fs.Int64("max-sender-bytes", def.MaxSenderBytes, "most bytes one sender may have queued for one device")
		maxSenderEnts  = fs.Int("max-sender-entries", def.MaxSenderEntries, "most envelopes one sender may have queued for one device")
		dedupWindow    = fs.Duration("dedup-window", def.DedupWindow.D(), "how long a delivered envelope is remembered")
		maxBoxesSrc    = fs.Int("max-mailboxes-per-source", def.MaxMailboxesPerSource, "most open pairing mailboxes from one network address")
		clientIPHeader = fs.String("client-ip-header", def.ClientIPHeader, "header a local TLS proxy puts the client address in (loopback connections only)")
	)
	if err := fs.Parse(args); err != nil {
		return def, false, err
	}
	if fs.NArg() > 0 {
		return def, false, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *showVersion {
		return def, true, nil
	}
	cfg := def
	if *configPath != "" {
		var err error
		if cfg, err = relay.LoadConfigFile(*configPath, def); err != nil {
			return def, false, err
		}
	}
	dur := func(d time.Duration) relay.Duration { return relay.Duration(d) }
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "listen":
			cfg.Listen = *listen
		case "origin":
			cfg.Origin = *origin
		case "tls-cert":
			cfg.TLSCert = *tlsCert
		case "tls-key":
			cfg.TLSKey = *tlsKey
		case "insecure-ws":
			cfg.InsecureWS = *insecureWS
		case "data-dir":
			cfg.DataDir = *dataDir
		case "retention":
			cfg.Retention = dur(*retention)
		case "max-envelope-bytes":
			cfg.MaxEnvelopeBytes = *maxEnv
		case "max-queue-bytes":
			cfg.MaxQueueBytes = *maxQueue
		case "max-store-bytes":
			cfg.MaxStoreBytes = *maxStore
		case "max-queue-entries":
			cfg.MaxQueueEntries = *maxEntries
		case "rate-per-second":
			cfg.RatePerSecond = *rate
		case "rate-burst":
			cfg.RateBurst = *burst
		case "auth-timeout":
			cfg.AuthTimeout = dur(*authTimeout)
		case "idle-timeout":
			cfg.IdleTimeout = dur(*idleTimeout)
		case "max-connections":
			cfg.MaxConnections = *maxConns
		case "mailbox-ttl":
			cfg.MailboxTTL = dur(*mailboxTTL)
		case "require-allow-lists":
			cfg.RequireAllowLists = *requireAllow
		case "max-sender-bytes":
			cfg.MaxSenderBytes = *maxSenderBytes
		case "max-sender-entries":
			cfg.MaxSenderEntries = *maxSenderEnts
		case "dedup-window":
			cfg.DedupWindow = dur(*dedupWindow)
		case "max-mailboxes-per-source":
			cfg.MaxMailboxesPerSource = *maxBoxesSrc
		case "client-ip-header":
			cfg.ClientIPHeader = *clientIPHeader
		}
	})
	return cfg, false, nil
}
