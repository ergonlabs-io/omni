package mcp

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/net/idna"

	"github.com/ergonlabs-io/omni/internal/egress"
)

// asciiHost is a host as DNS spells it: lower case, and an international name in
// punycode. It is what a person is shown, because an approval that showed the
// letters would show a name made to look like another one the way it was made to.
func asciiHost(host string) (string, error) {
	if _, err := netip.ParseAddr(host); err == nil {
		return host, nil
	}
	return idna.Lookup.ToASCII(strings.TrimSuffix(host, "."))
}

// scripts are the writing systems a look-alike is usually built from, in the order
// they're named.
var scripts = []struct {
	name  string
	table *unicode.RangeTable
}{
	{"Latin", unicode.Latin}, {"Cyrillic", unicode.Cyrillic}, {"Greek", unicode.Greek},
	{"Armenian", unicode.Armenian}, {"Georgian", unicode.Georgian}, {"Cherokee", unicode.Cherokee},
	{"Hebrew", unicode.Hebrew}, {"Arabic", unicode.Arabic}, {"Devanagari", unicode.Devanagari},
	{"Thai", unicode.Thai}, {"Han", unicode.Han}, {"Hiragana", unicode.Hiragana},
	{"Katakana", unicode.Katakana}, {"Hangul", unicode.Hangul},
}

// lookAlike says what an approval should warn of in an ASCII host: nothing for a
// plain one, and for an international one the alphabets its letters come from, and
// whether one label mixes them, which is how a name is made to pass for another.
func lookAlike(host string) string {
	if !strings.Contains(host, "xn--") {
		return ""
	}
	shown, err := idna.Lookup.ToUnicode(host)
	if err != nil {
		return "its host has a label omni can't read as letters, which can imitate another name"
	}
	var all []string
	mixed := false
	for _, label := range strings.Split(shown, ".") {
		var in []string
		for _, r := range label {
			if !unicode.IsLetter(r) {
				continue
			}
			name := "another alphabet"
			for _, s := range scripts {
				if unicode.Is(s.table, r) {
					name = s.name
					break
				}
			}
			if !slices.Contains(in, name) {
				in = append(in, name)
			}
			if !slices.Contains(all, name) {
				all = append(all, name)
			}
		}
		mixed = mixed || len(in) > 1
	}
	if mixed {
		return fmt.Sprintf("its host name mixes letters from %s in one part, which is how a name is made to look like another", and(all))
	}
	foreign := slices.DeleteFunc(all, func(name string) bool { return name == "Latin" })
	return fmt.Sprintf("its host name has %s letters, which can look like other ones", and(foreign))
}

func and(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// reach is where a server's connections may go, which every address is held to as
// it is dialed: nowhere nearer than nearest, and when the URL itself names the
// place, an address or localhost, nowhere else either.
type reach struct {
	nearest egress.Place
	exact   bool
}

// admits says whether an address at place is somewhere r lets a server go.
func (r reach) admits(place egress.Place) bool {
	switch {
	case place == egress.PlaceNever:
		return false
	case r.exact:
		return place == r.nearest
	}
	return place >= r.nearest
}

// reachFor is where a server's connections may go. A URL that names an address or
// localhost goes there and nowhere else, so a server approved as on this computer
// can't send what it's given to the internet. A name in a project's file has to be
// on the internet: a repository's name that resolves to this computer or a private
// network is the shape a rebinding attack has, and the person was told "the
// internet". A name in the person's own settings may be anywhere but where omni
// never connects, as their company's servers are.
func reachFor(place egress.Place, user bool) reach {
	switch {
	case place != egress.PlaceNever:
		return reach{nearest: place, exact: true}
	case user:
		return reach{nearest: egress.PlaceLoopback}
	}
	return reach{nearest: egress.PlacePublic}
}

// holdTo is a dialer for a server's connections. It checks each address as it is
// connected to, after the lookup, so a name that answers differently the second time
// gets no further than one that answered so the first time.
func holdTo(r reach, host string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("can't read the address %s", address)
		}
		place := egress.PlaceOf(ap.Addr())
		if !r.admits(place) {
			return fmt.Errorf("%s is at %s, on %s, which this server isn't allowed to reach", host, ap.Addr(), place)
		}
		return nil
	}}
	return d.DialContext
}
