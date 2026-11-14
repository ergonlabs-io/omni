package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/pairing"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/relay"
)

const peersHelp = `omni peers — the devices this one is paired with

USAGE
    omni peers [--json]
    omni peers pair [CODE] [--name NAME] [--for DURATION] [--relay URL]
    omni peers revoke NAME
    omni peers renew NAME [--for DURATION]
    omni peers vouch DEVICE --to PEER
    omni peers vouches
    omni peers accept ID [--name NAME] [--for DURATION]
    omni peers reject ID

With nothing, lists the paired devices: the name you gave each, its key's
fingerprint, and how long its grant runs.

pair, with no code, shows a code like 7KQ3-M9XD-2RTV and waits up to ten
minutes. On the other device, run omni peers pair with that code. The two meet
in the first relay of omni.conf's [relay] urls (or --relay), and each pins the
other's key. The code works once: a wrong code, or a second try, burns it, and
you start again. Both sides then show the same safety number; read it to each
other over a call if you want to be sure nobody stood in the middle.

You name your peers: --name sets what this device calls the other one, which
otherwise takes the name the other device goes by. A grant runs 7 days unless
--for says otherwise (like 12h or 30d, at most 365d); renew extends it.

revoke stops trusting a device at once, a running daemon included. Pair again
to undo it.

A device that comes back with a different key is refused, loudly, unless it
shows a succession statement signed by its old key (omni device rotate-key
writes one); then it is re-pinned, and the change is shown.

vouch tells PEER that DEVICE, also paired with this one, is the same person's
(through the daemon and its relays). Nothing changes on PEER until its person
runs omni peers accept there. vouches lists those waiting here.
`

func runPeers(inv *Invocation) int {
	args := inv.SubcommandArgs
	verb := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, args = args[0], args[1:]
	}
	if slicesContain(args, "--help") || slicesContain(args, "-h") {
		fmt.Fprint(os.Stdout, peersHelp)
		return exitOK
	}
	home, err := config.Home()
	if err != nil {
		return report(err)
	}
	switch verb {
	case "", "list":
		return peersList(home, args)
	case "pair":
		return peersPair(home, args)
	case "revoke":
		return peersRevoke(home, args)
	case "renew":
		return peersRenew(home, args)
	case "vouch":
		return peersVouch(args)
	case "vouches":
		return peersVouches(home, args)
	case "accept":
		return peersAccept(home, args)
	case "reject":
		return peersReject(home, args)
	}
	errorf("unknown peers command %q\n", verb)
	fmt.Fprint(os.Stderr, peersHelp)
	return exitUsage
}

func slicesContain(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// peerFlags reads the flags a peers command takes: names it allows, each with a
// value, and at most the number of positional arguments it takes.
func peerFlags(args []string, allowed []string, positional int) (map[string]string, []string, error) {
	flags := map[string]string{}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			pos = append(pos, a)
			continue
		}
		name, value, has := strings.Cut(a[2:], "=")
		if !slicesContain(allowed, name) {
			return nil, nil, fmt.Errorf("unknown flag --%s", name)
		}
		if name == "json" {
			flags[name] = "true"
			continue
		}
		if !has {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("--%s takes a value", name)
			}
			i++
			value = args[i]
		}
		flags[name] = value
	}
	if len(pos) > positional {
		return nil, nil, fmt.Errorf("too many arguments: %s", strings.Join(pos, " "))
	}
	return flags, pos, nil
}

func usage(err error) int {
	errorf("%v\n", err)
	fmt.Fprint(os.Stderr, peersHelp)
	return exitUsage
}

// grantFor reads --for: a duration like 12h, or days like 30d.
func grantFor(flags map[string]string) (time.Duration, error) {
	v, ok := flags["for"]
	if !ok {
		return 0, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("--for %q: want a duration like 12h or 30d", v)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(v); err != nil {
			return 0, fmt.Errorf("--for %q: want a duration like 12h or 30d", v)
		}
	}
	if d < time.Minute || d > pairing.MaxGrant {
		return 0, fmt.Errorf("--for %q: a grant runs from a minute to 365d", v)
	}
	return d, nil
}

func peersList(home string, args []string) int {
	flags, _, err := peerFlags(args, []string{"json"}, 0)
	if err != nil {
		return usage(err)
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	peers, err := store.List()
	if err != nil {
		return report(err)
	}
	now := time.Now()
	type shown struct {
		Name        string                `json:"name"`
		Device      string                `json:"device"`
		Fingerprint string                `json:"fingerprint"`
		State       string                `json:"state"` // live, expired or revoked
		PairedAt    time.Time             `json:"paired_at,omitzero"`
		GrantUntil  time.Time             `json:"grant_until,omitzero"`
		RevokedAt   time.Time             `json:"revoked_at,omitzero"`
		VouchedBy   string                `json:"vouched_by,omitempty"`
		Events      []peerproto.PeerEvent `json:"events,omitempty"`
	}
	out := []shown{}
	for _, p := range peers {
		state := "live"
		switch {
		case p.Revoked:
			state = "revoked"
		case p.Expired(now):
			state = "expired"
		}
		out = append(out, shown{Name: p.Name, Device: string(p.Device), Fingerprint: identity.Fingerprint(p.Identity), State: state,
			PairedAt: p.PairedAt, GrantUntil: p.GrantUntil, RevokedAt: p.RevokedAt, VouchedBy: p.VouchedBy, Events: p.Events})
	}
	if flags["json"] != "" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return report(err)
		}
		return exitOK
	}
	if len(out) == 0 {
		fmt.Fprintln(os.Stdout, "No paired devices. Pair one with: omni peers pair")
		return exitOK
	}
	for _, p := range out {
		line := fmt.Sprintf("%s  %s  %s", p.Name, p.Fingerprint, p.State)
		switch p.State {
		case "live":
			if !p.GrantUntil.IsZero() {
				line += " until " + p.GrantUntil.Local().Format(time.DateTime)
			}
		case "expired":
			line += " since " + p.GrantUntil.Local().Format(time.DateTime) + " (omni peers renew " + p.Name + ")"
		}
		if p.VouchedBy != "" {
			line += "  vouched for by " + p.VouchedBy
		}
		fmt.Fprintln(os.Stdout, line)
		for _, e := range p.Events {
			switch e.Kind {
			case peerproto.EventKeyRefused:
				fmt.Fprintf(os.Stdout, "    WARNING %s: a different key, %s, was offered for this device without a succession statement, and refused\n",
					e.At.Local().Format(time.DateTime), e.Detail)
			case peerproto.EventRotated:
				fmt.Fprintf(os.Stdout, "    %s: key rotated on a valid succession statement: %s\n", e.At.Local().Format(time.DateTime), e.Detail)
			}
		}
	}
	return exitOK
}

func thisDevice(home string) (identity.DeviceID, error) {
	name, ok, err := identity.DeviceName(home)
	if err != nil {
		return "", err
	}
	if !ok {
		name = identity.DefaultDeviceName()
	}
	return identity.DeviceID(name), nil
}

func pairRelay(home string, flags map[string]string) (string, error) {
	if r := flags["relay"]; r != "" {
		return r, nil
	}
	eff, err := config.LoadFrom(home, daemon.NativeAgent, config.AgentDefaults{})
	if err != nil {
		return "", err
	}
	if len(eff.Relay.URLs) == 0 {
		return "", &failure{code: exitConfig, msg: "pairing goes through a relay, and none is set", hints: []string{
			"list one in omni.conf: [relay] urls = [\"wss://relay.example.com\"]", "or name one with --relay"}}
	}
	return eff.Relay.URLs[0], nil
}

func peersPair(home string, args []string) int {
	flags, pos, err := peerFlags(args, []string{"name", "for", "relay"}, 1)
	if err != nil {
		return usage(err)
	}
	grant, err := grantFor(flags)
	if err != nil {
		return usage(err)
	}
	origin, err := pairRelay(home, flags)
	if err != nil {
		return report(err)
	}
	device, err := thisDevice(home)
	if err != nil {
		return report(err)
	}
	o := pairing.Options{
		Home: home, Device: device, Origin: origin, Name: flags["name"], Grant: grant,
		// ws:// is taken only for a relay on this machine, for trying it out.
		Dial: relay.DialOptions{AllowInsecure: true},
		OnCode: func(c pairing.Code) {
			fmt.Fprintf(os.Stdout, "Pairing code: %s\nOn the other device, run: omni peers pair %s\nWaiting up to %s...\n",
				c, c, pairing.CodeLife)
		},
	}
	if len(pos) == 1 {
		c, err := pairing.ParseCode(pos[0])
		if err != nil {
			return usage(err)
		}
		o.Code = &c
	}
	ctx, stop := signalContext()
	defer stop()
	res, err := pairing.Pair(ctx, o)
	if err != nil {
		var kc *peerproto.KeyChangeError
		if errors.As(err, &kc) {
			return report(&failure{code: exitDataErr, msg: kc.Error()})
		}
		return report(err)
	}
	p := res.Peer
	if res.Rotated != "" {
		fmt.Fprintf(os.Stdout, "%s rotated its key: %s -> %s, on a valid succession statement.\n",
			p.Name, res.Rotated, identity.Fingerprint(p.Identity))
	}
	fmt.Fprintf(os.Stdout, "Paired with %s (it calls itself %s)\nfingerprint: %s\nsafety number: %s\ngrant until: %s\n",
		p.Name, p.Device, identity.Fingerprint(p.Identity), res.SafetyNumber, p.GrantUntil.Local().Format(time.DateTime))
	fmt.Fprintln(os.Stdout, "The other device shows the same safety number. Compare them out of band if you want to be sure.")
	return exitOK
}

func peersRevoke(home string, args []string) int {
	_, pos, err := peerFlags(args, nil, 1)
	if err != nil || len(pos) != 1 {
		return usage(errors.Join(err, errors.New("revoke takes the peer's name")))
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	p, err := store.RevokeName(pos[0])
	if err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stdout, "revoked: %s (%s). Nothing it sends is taken from now on.\n", p.Name, identity.Fingerprint(p.Identity))
	return exitOK
}

func peersRenew(home string, args []string) int {
	flags, pos, err := peerFlags(args, []string{"for"}, 1)
	if err != nil || len(pos) != 1 {
		return usage(errors.Join(err, errors.New("renew takes the peer's name")))
	}
	grant, err := grantFor(flags)
	if err != nil {
		return usage(err)
	}
	if grant == 0 {
		grant = pairing.DefaultGrant
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	p, err := store.Renew(pos[0], time.Now().Add(grant))
	if err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stdout, "renewed: %s until %s\n", p.Name, p.GrantUntil.Local().Format(time.DateTime))
	return exitOK
}

func peersVouch(args []string) int {
	flags, pos, err := peerFlags(args, []string{"to"}, 1)
	if err != nil || len(pos) != 1 || flags["to"] == "" {
		return usage(errors.Join(err, errors.New("vouch takes the device to vouch for, and --to the peer to tell")))
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	var got api.PeerVouchResult
	if err := d.call(ctx, "peer.vouch", api.PeerVouchParams{Device: pos[0], To: flags["to"]}, &got); err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stdout, "vouch %s sent to %s. Its person accepts it there with: omni peers accept %s (before %s)\n",
		got.ID, flags["to"], got.ID, got.Expires)
	return exitOK
}

func peersVouches(home string, args []string) int {
	if _, _, err := peerFlags(args, nil, 0); err != nil {
		return usage(err)
	}
	list, err := pairing.ListVouches(home, time.Now())
	if err != nil {
		return report(err)
	}
	if len(list) == 0 {
		fmt.Fprintln(os.Stdout, "No vouches waiting.")
		return exitOK
	}
	for _, v := range list {
		fmt.Fprintf(os.Stdout, "%s  %s vouches for %s  %s  safety number %s  until %s\n",
			v.ID, v.Voucher, v.Device, v.Fingerprint, v.SafetyNumber, v.Expires.Local().Format(time.DateTime))
		if v.Problem != "" {
			fmt.Fprintf(os.Stdout, "    can't be accepted: %s\n", v.Problem)
		}
	}
	fmt.Fprintln(os.Stdout, "Accept one with: omni peers accept ID [--name NAME]")
	return exitOK
}

func peersAccept(home string, args []string) int {
	flags, pos, err := peerFlags(args, []string{"name", "for"}, 1)
	if err != nil || len(pos) != 1 {
		return usage(errors.Join(err, errors.New("accept takes the vouch's id")))
	}
	grant, err := grantFor(flags)
	if err != nil {
		return usage(err)
	}
	if flags["name"] != "" {
		if err := peerproto.CheckPeerName(flags["name"]); err != nil {
			return usage(err)
		}
	}
	res, err := pairing.AcceptVouch(home, pos[0], flags["name"], grant, time.Now())
	if err != nil {
		var kc *peerproto.KeyChangeError
		if errors.As(err, &kc) {
			return report(&failure{code: exitDataErr, msg: kc.Error()})
		}
		return report(err)
	}
	p := res.Peer
	fmt.Fprintf(os.Stdout, "Paired with %s on %s's vouch\nfingerprint: %s\nsafety number: %s\ngrant until: %s\n",
		p.Name, p.VouchedBy, identity.Fingerprint(p.Identity), res.SafetyNumber, p.GrantUntil.Local().Format(time.DateTime))
	return exitOK
}

func peersReject(home string, args []string) int {
	_, pos, err := peerFlags(args, nil, 1)
	if err != nil || len(pos) != 1 {
		return usage(errors.Join(err, errors.New("reject takes the vouch's id")))
	}
	if err := pairing.RejectVouch(home, pos[0]); err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stdout, "rejected vouch %s\n", pos[0])
	return exitOK
}
