package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/pairing"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/relay"
	"golang.org/x/term"
)

const peersHelp = `omni peers — the devices this one is paired with

USAGE
    omni peers [--json]
    omni peers pair [CODE] [--name NAME] [--for DURATION] [--relay URL]
    omni peers show NAME [--json]
    omni peers rename NAME NEW-NAME
    omni peers revoke NAME [--vouched]
    omni peers pause
    omni peers resume
    omni peers renew NAME [--for DURATION]
    omni peers allow NAME WHAT...
    omni peers deny NAME [WHAT...]
    omni peers mine NAME
    omni peers notmine NAME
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

You name your peers. pair and accept need a name for the other device: --name
NAME, or, at a terminal, omni asks for one before it does anything else. Without
a terminal and without --name, it is an error. What a device calls itself is
shown ("it calls itself ..."), but it is never used as the name here, and policy
never matches it. The names parent, child and person can't be used. A grant runs 7 days
unless --for says otherwise (like 12h or 30d, at most 365d); renew extends it.

rename NAME NEW-NAME changes a name. Policy rules written for the old name stop
matching. Rules by key (peer key:SHA256:...) keep matching. Policy names a peer
by its local name, or by its pinned key's fingerprint (exact, no patterns).

show NAME [--json] prints the name, what the device calls itself, the key's
fingerprint, the safety number of the pair, its state and grant, who vouched
for it, and the key's history: pairings, rotations, refused key changes,
renames and revokes. NAME may also be a fingerprint.

pause is a kill switch. While it is on, nothing from any paired device is opened
or stored, a running daemon included. It takes effect at the next envelope, with
no restart. Messages wait at the relay. The daemon logs the pause, and omni
status says so. Sending is not affected. resume undoes it; what waited arrives
through the usual checks, so a device revoked in between is still refused. While
it is on, omni peers shows a PAUSED line.

revoke stops trusting a device at once, a running daemon included. Pair again
to undo it. A device accepted on another's vouch records who vouched, by name
and key. Revoking that device lists the devices it vouched for. They stay
trusted unless --vouched is given, which revokes them with it.

A device that comes back with a different key is refused, loudly, unless it
shows a succession statement signed by its old key (omni device rotate-key
writes one); then it is re-pinned, and the change is shown.

allow and deny set what a paired device may do on this one as a remote client.
WHAT is any of attach (watch a session), chat (send it prompts), approve
(answer its approvals) and control (stop, interrupt, start one in a project), or
the grants' own names: session.observe, session.prompt, approval.decide,
session.manage. allow adds to what the device may already do; deny takes away
the ones named, or every one if none is named. Nothing is allowed until you say
so, and pairing again clears it. What you allow is a ceiling, not access: a
device sees only the sessions you share with my-devices (or with it by name,
peer:NAME) in a project's sharing setting, at most at the level shared, and a
device nothing is shared with sees nothing.

mine marks a paired device as one of your own devices, and notmine unmarks it.
Only a device marked yours is in my-devices or can be named in peer: sharing,
so a device that isn't sees nothing here; sharing with another person's peer
isn't available yet. Pairing again clears the mark; a key rotation keeps it.
Mark only devices that are yours: their messages count as yours, not as
outside content. From the other device, address a
session as DEVICE/PROJECT/SESSION (DEVICE/SESSION if it has no project) in omni
attach, omni chat and omni approve --session, and list that device's sessions
with omni sessions --device DEVICE. The traffic goes through the relay,
end to end encrypted. A yes to an approval on a session that took in outside
content still needs a person at a terminal on this device, so from a remote device
only a no works there. pause and revoke cut an attached device off at once.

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
	case "show":
		return peersShow(home, args)
	case "rename":
		return peersRename(home, args)
	case "revoke":
		return peersRevoke(home, args)
	case "pause":
		return peersPause(home, args)
	case "resume":
		return peersResume(home, args)
	case "renew":
		return peersRenew(home, args)
	case "allow":
		return peersAllow(home, args)
	case "deny":
		return peersDeny(home, args)
	case "mine":
		return peersMine(home, args, true)
	case "notmine":
		return peersMine(home, args, false)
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

// peerSwitches are the flags that take no value.
var peerSwitches = []string{"json", "vouched"}

// peerFlags reads the flags a peers command takes: names it allows, each with a
// value (except the switches), and at most the number of positional arguments it
// takes.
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
		if slicesContain(peerSwitches, name) {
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
	pausedSince, paused, err := store.Paused()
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
		VouchedKey  string                `json:"vouched_by_key,omitempty"`
		Events      []peerproto.PeerEvent `json:"events,omitempty"`
		Remote      []string              `json:"remote,omitempty"`
		Own         bool                  `json:"own,omitempty"`
		KeyRefusals int64                 `json:"key_refusals,omitempty"`
		LastRefusal time.Time             `json:"last_key_refusal,omitzero"`
	}
	out := []shown{}
	for _, p := range peers {
		out = append(out, shown{Name: p.Name, Device: string(p.Device), Fingerprint: identity.Fingerprint(p.Identity), State: peerState(p, now),
			PairedAt: p.PairedAt, GrantUntil: p.GrantUntil, RevokedAt: p.RevokedAt, VouchedBy: p.VouchedBy, VouchedKey: p.VouchedByKey, Events: p.Events, Remote: p.Remote, Own: p.Own,
			KeyRefusals: p.KeyRefusals, LastRefusal: p.LastKeyRefusal})
	}
	if flags["json"] != "" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return report(err)
		}
		return exitOK
	}
	if paused {
		fmt.Fprintf(os.Stdout, "PAUSED since %s: nothing from any paired device is taken (omni peers resume)\n", localTime(pausedSince))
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
		if p.Own {
			line += "  yours"
		}
		if len(p.Remote) > 0 {
			line += "  remote: " + strings.Join(remoteWords(p.Remote), ", ")
		}
		fmt.Fprintln(os.Stdout, line)
		if p.KeyRefusals > 0 {
			fmt.Fprintf(os.Stdout, "    %s\n", keyRefusalsLine(p.KeyRefusals, p.LastRefusal))
		}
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

// peerState is live, expired or revoked.
func peerState(p peerproto.Peer, now time.Time) string {
	switch {
	case p.Revoked:
		return "revoked"
	case p.Expired(now):
		return "expired"
	}
	return "live"
}

func localTime(t time.Time) string { return t.Local().Format(time.DateTime) }

// peerStateText is the state in words, for show.
func peerStateText(p peerproto.Peer, now time.Time) string {
	switch peerState(p, now) {
	case "revoked":
		if p.RevokedAt.IsZero() {
			return "revoked"
		}
		return "revoked " + localTime(p.RevokedAt)
	case "expired":
		return "expired since " + localTime(p.GrantUntil)
	}
	if p.GrantUntil.IsZero() {
		return "live"
	}
	return "live until " + localTime(p.GrantUntil)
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

// The seams for asking a person to name a device: tests swap them.
var (
	nameIsTerminal = func() bool {
		return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
	}
	nameInput io.Reader = os.Stdin
)

// chooseName is the local name for a device this person is about to trust: --name,
// or else asked here, before anything else happens. A name is never taken from the
// other device, so with no terminal to ask at it is a usage error.
func chooseName(verb, given string) (string, error) {
	if given != "" {
		return given, peerproto.CheckPeerName(given)
	}
	if !nameIsTerminal() {
		return "", fmt.Errorf("%s needs --name: you name your peers; what a device calls itself is never used here", verb)
	}
	in := bufio.NewReader(nameInput)
	var err error
	for try := 0; try < 2; try++ {
		fmt.Fprint(os.Stderr, "Name for the other device (yours to choose; lower case letters, digits, dashes): ")
		line, rerr := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if rerr != nil && line == "" {
			return "", fmt.Errorf("%s needs a name for the other device: %w", verb, rerr)
		}
		if err = peerproto.CheckPeerName(line); err == nil {
			return line, nil
		}
		fmt.Fprintf(os.Stderr, "%v\n", err)
	}
	return "", err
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
	name, err := chooseName("pair", flags["name"])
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
		Home: home, Device: device, Origin: origin, Name: name, Grant: grant,
		// The peer learns which message bodies this build reads.
		MessageVersions: inbox.RemoteVersions,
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
	if res.Unquarantined {
		fmt.Fprintf(os.Stdout, "%s's key had been caught sending from two devices at once. Pairing again lets it in; "+
			"if a copy of it is still running, it will be caught again.\n", p.Name)
	}
	fmt.Fprintf(os.Stdout, "Paired with %s (it calls itself %s)\nfingerprint: %s\nsafety number: %s\ngrant until: %s\n",
		p.Name, p.Device, identity.Fingerprint(p.Identity), res.SafetyNumber, p.GrantUntil.Local().Format(time.DateTime))
	fmt.Fprintln(os.Stdout, "The other device shows the same safety number. Compare them out of band if you want to be sure.")
	return exitOK
}

func peersRevoke(home string, args []string) int {
	flags, pos, err := peerFlags(args, []string{"vouched"}, 1)
	if err != nil || len(pos) != 1 {
		return usage(errors.Join(err, errors.New("revoke takes the peer's name")))
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	with := flags["vouched"] != ""
	p, vouched, err := store.RevokeName(pos[0], with)
	if err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stdout, "revoked: %s (%s). Nothing it sends is taken from now on.\n", p.Name, identity.Fingerprint(p.Identity))
	if len(vouched) > 0 {
		names := make([]string, len(vouched))
		for i, v := range vouched {
			names[i] = v.Name
		}
		list := strings.Join(names, ", ")
		if with {
			fmt.Fprintf(os.Stdout, "Revoked with it, because it vouched for them: %s\n", list)
		} else {
			fmt.Fprintf(os.Stdout, "It vouched for: %s. They are still trusted. Revoke them too with: omni peers revoke %s --vouched\n", list, p.Name)
		}
	}
	return exitOK
}

func peersRename(home string, args []string) int {
	_, pos, err := peerFlags(args, nil, 2)
	if err != nil || len(pos) != 2 {
		return usage(errors.Join(err, errors.New("rename takes the peer's name and the new name")))
	}
	if err := peerproto.CheckPeerName(pos[1]); err != nil {
		return usage(err)
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	p, err := store.Rename(pos[0], pos[1])
	if err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stdout, "renamed: %s -> %s (%s)\n", pos[0], p.Name, identity.Fingerprint(p.Identity))
	fmt.Fprintf(os.Stdout, "Policy rules written for %q no longer match it; rules by key still do.\n", pos[0])
	return exitOK
}

func peersPause(home string, args []string) int {
	if _, _, err := peerFlags(args, nil, 0); err != nil {
		return usage(err)
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	since, already, err := store.Pause()
	if err != nil {
		return report(err)
	}
	if already {
		fmt.Fprintf(os.Stdout, "already paused since %s. Undo with: omni peers resume\n", localTime(since))
		return exitOK
	}
	fmt.Fprintln(os.Stdout, "paused: nothing from any paired device is taken from now on, a running daemon included. Messages wait at the relay. Undo with: omni peers resume")
	return exitOK
}

func peersResume(home string, args []string) int {
	if _, _, err := peerFlags(args, nil, 0); err != nil {
		return usage(err)
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	since, was, err := store.Resume()
	if err != nil {
		return report(err)
	}
	if !was {
		fmt.Fprintln(os.Stdout, "not paused")
		return exitOK
	}
	fmt.Fprintf(os.Stdout, "resumed: messages from paired devices are taken again (paused since %s)\n", localTime(since))
	return exitOK
}

// findPeer is the pin called name, or the current pin with that fingerprint.
func findPeer(store *peerproto.PinnedPeers, name string) (peerproto.Peer, error) {
	p, ok, err := store.ByName(name)
	if err != nil || ok {
		return p, err
	}
	if strings.HasPrefix(name, "SHA256:") {
		all, err := store.List()
		if err != nil {
			return peerproto.Peer{}, err
		}
		var found *peerproto.Peer
		for i, c := range all {
			if identity.Fingerprint(c.Identity) != name {
				continue
			}
			if found == nil || (!c.Revoked && c.SucceededAt.IsZero()) {
				found = &all[i]
			}
		}
		if found != nil {
			return *found, nil
		}
	}
	return peerproto.Peer{}, fmt.Errorf("%w: %q", peerproto.ErrNoSuchPeer, name)
}

// peerHistory is the pin's events, in the order the store kept them (oldest first). A pin from before events were
// kept gets a first line made from when it was paired.
func peerHistory(p peerproto.Peer) []peerproto.PeerEvent {
	ev := slices.Clone(p.Events)
	for _, e := range ev {
		if e.Kind == peerproto.EventPaired {
			return ev
		}
	}
	if p.PairedAt.IsZero() {
		return ev
	}
	first := peerproto.PeerEvent{At: p.PairedAt, Kind: peerproto.EventPaired, Detail: identity.Fingerprint(p.Identity)}
	return append([]peerproto.PeerEvent{first}, ev...)
}

// keyRefusalsLine says what the count of envelopes refused with another key means:
// nothing certain, since anyone holding this device's envelope key can send them.
func keyRefusalsLine(n int64, last time.Time) string {
	return fmt.Sprintf("%d message(s) naming this device came from a key that isn't pinned and were refused, the last %s. "+
		"They can't be verified: anyone holding this device's envelope key can send them, so they don't show the device changed its key",
		n, localTime(last))
}

func historyLine(e peerproto.PeerEvent) string {
	at := localTime(e.At)
	with := func(what string) string {
		if e.Detail == "" {
			return at + ": " + what
		}
		return at + ": " + what + ": " + e.Detail
	}
	switch e.Kind {
	case peerproto.EventPaired:
		return with("paired")
	case peerproto.EventRotated:
		return with("key rotated on a valid succession statement")
	case peerproto.EventKeyRefused:
		return "WARNING " + at + ": a different key, " + e.Detail + ", was offered for this device without a succession statement, and refused"
	case peerproto.EventRevoked:
		return with("revoked")
	case peerproto.EventRenamed:
		return with("renamed")
	}
	return with(e.Kind)
}

func peersShow(home string, args []string) int {
	flags, pos, err := peerFlags(args, []string{"json"}, 1)
	if err != nil || len(pos) != 1 {
		return usage(errors.Join(err, errors.New("show takes the peer's name")))
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	p, err := findPeer(store, pos[0])
	if err != nil {
		return report(err)
	}
	voucher, haveVoucher, err := store.Voucher(p)
	if err != nil {
		return report(err)
	}
	_, paused, err := store.Paused()
	if err != nil {
		return report(err)
	}
	// show never makes this device a key; without one there is no safety number.
	safety, noKey := "", false
	switch key, err := identity.LoadDeviceKey(home); {
	case err == nil:
		safety = pairing.SafetyNumber(p.Identity, key.Public())
	case errors.Is(err, identity.ErrNoKey):
		noKey = true
	default:
		return report(err)
	}
	now := time.Now()
	fp := identity.Fingerprint(p.Identity)
	voucherName := p.VouchedBy
	if haveVoucher {
		voucherName = voucher.Name
	}
	history := peerHistory(p)

	if flags["json"] != "" {
		type event struct {
			At     time.Time `json:"at,omitzero"`
			Kind   string    `json:"kind"`
			Detail string    `json:"detail,omitempty"`
		}
		evs := []event{}
		for _, e := range history {
			evs = append(evs, event{At: e.At, Kind: e.Kind, Detail: e.Detail})
		}
		out := struct {
			Name           string    `json:"name"`
			Device         string    `json:"device"`
			Fingerprint    string    `json:"fingerprint"`
			SafetyNumber   string    `json:"safety_number,omitempty"`
			State          string    `json:"state"`
			PairedAt       time.Time `json:"paired_at,omitzero"`
			GrantUntil     time.Time `json:"grant_until,omitzero"`
			RevokedAt      time.Time `json:"revoked_at,omitzero"`
			VouchedBy      string    `json:"vouched_by,omitempty"`
			VouchedByKey   string    `json:"vouched_by_key,omitempty"`
			VoucherRevoked bool      `json:"voucher_revoked"`
			Events         []event   `json:"events"`
			Paused         bool      `json:"paused"`
			Remote         []string  `json:"remote"`
			Own            bool      `json:"own"`
			KeyRefusals    int64     `json:"key_refusals,omitempty"`
			LastRefusal    time.Time `json:"last_key_refusal,omitzero"`
		}{p.Name, string(p.Device), fp, safety, peerState(p, now), p.PairedAt, p.GrantUntil, p.RevokedAt,
			voucherName, p.VouchedByKey, haveVoucher && voucher.Revoked, evs, paused, append([]string{}, p.Remote...),
			p.Own, p.KeyRefusals, p.LastKeyRefusal}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return report(err)
		}
		return exitOK
	}

	w := os.Stdout
	fmt.Fprintf(w, "name: %s\n", p.Name)
	fmt.Fprintf(w, "calls itself: %s   (shown only; never used to match)\n", p.Device)
	fmt.Fprintf(w, "fingerprint: %s\n", fp)
	if noKey {
		fmt.Fprintln(w, "safety number: not shown, this device has no key yet (omni whoami makes one)")
	} else {
		fmt.Fprintf(w, "safety number: %s\n", safety)
	}
	fmt.Fprintf(w, "state: %s\n", peerStateText(p, now))
	if !p.PairedAt.IsZero() {
		fmt.Fprintf(w, "paired: %s\n", localTime(p.PairedAt))
	}
	if voucherName != "" || p.VouchedByKey != "" {
		line := "vouched for by: " + voucherName
		switch {
		case haveVoucher:
			line += " (" + identity.Fingerprint(voucher.Identity) + ")"
			if voucher.Revoked {
				line += " — which was revoked"
				if !voucher.RevokedAt.IsZero() {
					line += " " + localTime(voucher.RevokedAt)
				}
			}
		case p.VouchedByKey != "":
			line += " (" + p.VouchedByKey + ") — no longer paired"
		}
		fmt.Fprintln(w, line)
	}
	fmt.Fprintf(w, "remote control: %s\n", remoteSummary(p.Remote))
	if p.Own {
		fmt.Fprintln(w, "yours: marked as one of your own devices (omni peers mine)")
	}
	fmt.Fprintln(w, "history:")
	for _, e := range history {
		fmt.Fprintf(w, "    %s\n", historyLine(e))
	}
	if p.KeyRefusals > 0 {
		fmt.Fprintf(w, "refused: %s\n", keyRefusalsLine(p.KeyRefusals, p.LastKeyRefusal))
	}
	if paused {
		fmt.Fprintln(w, "Inbound traffic is paused: nothing from any paired device is taken (omni peers resume)")
	}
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
	name, err := chooseName("accept", flags["name"])
	if err != nil {
		return usage(err)
	}
	res, err := pairing.AcceptVouch(home, pos[0], name, grant, time.Now())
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

// remoteWordFor maps what a person types to a client API grant.
var remoteWordFor = map[string]string{
	"attach":          "session.observe",
	"chat":            "session.prompt",
	"approve":         "approval.decide",
	"control":         "session.manage",
	"session.observe": "session.observe",
	"session.prompt":  "session.prompt",
	"approval.decide": "approval.decide",
	"session.manage":  "session.manage",
}

// remoteWords are the words for grants, in a fixed order.
var remoteOrder = []struct{ word, grant string }{
	{"attach", "session.observe"}, {"chat", "session.prompt"}, {"approve", "approval.decide"}, {"control", "session.manage"},
}

// parseRemoteWords turns attach, chat, approve and control (or the grant names) into
// grants, without repeats, in a fixed order.
func parseRemoteWords(words []string) ([]string, error) {
	got := map[string]bool{}
	for _, w := range words {
		g, ok := remoteWordFor[w]
		if !ok {
			return nil, fmt.Errorf("unknown remote permission %q: use attach, chat, approve or control", w)
		}
		got[g] = true
	}
	var grants []string
	for _, o := range remoteOrder {
		if got[o.grant] {
			grants = append(grants, o.grant)
		}
	}
	return grants, nil
}

// remoteWords is grants as the words a person uses.
func remoteWords(grants []string) []string {
	var out []string
	for _, o := range remoteOrder {
		if slices.Contains(grants, o.grant) {
			out = append(out, o.word)
		}
	}
	return out
}

func remoteSummary(grants []string) string {
	if w := remoteWords(grants); len(w) > 0 {
		return strings.Join(w, ", ")
	}
	return "none"
}

func remoteResult(p peerproto.Peer) {
	if w := remoteWords(p.Remote); len(w) > 0 {
		fmt.Fprintf(os.Stdout, "%s may now: %s\n", p.Name, strings.Join(w, ", "))
		if slices.Contains(p.Remote, "approval.decide") {
			fmt.Fprintln(os.Stdout, "note: a yes to an approval on a session that took in outside content still needs a person at a terminal on this device, so from a remote device only a no works there.")
		}
		return
	}
	fmt.Fprintf(os.Stdout, "%s may do nothing on this device as a remote client\n", p.Name)
}

func peersAllow(home string, args []string) int {
	_, pos, err := peerFlags(args, nil, 1<<10)
	if err != nil || len(pos) < 2 {
		return usage(errors.Join(err, errors.New("allow takes the peer's name and what to allow: attach, chat, approve, control")))
	}
	add, err := parseRemoteWords(pos[1:])
	if err != nil {
		return usage(err)
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	cur, err := findPeer(store, pos[0])
	if err != nil {
		return report(err)
	}
	p, err := store.SetRemote(cur.Name, slices.Concat(cur.Remote, add))
	if err != nil {
		return report(err)
	}
	remoteResult(p)
	return exitOK
}

func peersDeny(home string, args []string) int {
	_, pos, err := peerFlags(args, nil, 1<<10)
	if err != nil || len(pos) < 1 {
		return usage(errors.Join(err, errors.New("deny takes the peer's name, and what to deny: attach, chat, approve, control (all if none)")))
	}
	drop, err := parseRemoteWords(pos[1:])
	if err != nil {
		return usage(err)
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	cur, err := findPeer(store, pos[0])
	if err != nil {
		return report(err)
	}
	keep := []string{}
	if len(drop) > 0 {
		keep = slices.DeleteFunc(slices.Clone(cur.Remote), func(g string) bool { return slices.Contains(drop, g) })
	}
	p, err := store.SetRemote(cur.Name, keep)
	if err != nil {
		return report(err)
	}
	remoteResult(p)
	return exitOK
}

// peersMine marks a paired device as one of this person's own devices, or unmarks
// it. Nothing else does: not pairing, and not a remote grant.
func peersMine(home string, args []string, own bool) int {
	_, pos, err := peerFlags(args, nil, 1)
	if err != nil || len(pos) != 1 {
		return usage(errors.Join(err, errors.New("mine and notmine take the peer's name")))
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return report(err)
	}
	cur, err := findPeer(store, pos[0])
	if err != nil {
		return report(err)
	}
	p, err := store.SetOwn(cur.Name, own)
	if err != nil {
		return report(err)
	}
	if !own {
		fmt.Fprintf(os.Stdout, "%s is no longer marked as yours: it leaves my-devices, and peer:%s sharing entries reach it no more\n", p.Name, p.Name)
		return exitOK
	}
	fmt.Fprintf(os.Stdout, "%s is now marked as one of your own devices.\n", p.Name)
	fmt.Fprintf(os.Stdout, "warning: only do this for a device that is yours. Projects shared with my-devices, or with peer:%s, reach it, and as you: its messages don't count as outside content.\n", p.Name)
	if len(p.Remote) == 0 {
		fmt.Fprintf(os.Stdout, "It may do nothing as a remote client yet: omni peers allow %s attach\n", p.Name)
	}
	return exitOK
}
