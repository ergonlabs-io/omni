package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"golang.org/x/term"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

const gatewayHelp = `omni gateway — connect omni to an inference gateway

USAGE
    omni gateway [--json]
    omni gateway add <name> --url <url> [flags]
    omni gateway change <name> --url <url> [flags]
    omni gateway key <name>
    omni gateway certs <name> [--ca <file>] [--cert <file> --cert-key <file>]
    omni gateway certs <name> [--no-ca] [--no-cert]
    omni gateway test <name> [--model <model>]
    omni gateway refresh <name>
    omni gateway use <name> [--model <model>]
    omni gateway use --none
    omni gateway remove <name>

A gateway is somewhere omni's own sessions can send prompts. Adding one sends
nothing and selects nothing. "test" makes one small call, and "use" sends new
sessions there. Claude Code and Codex aren't affected. "refresh" asks the gateway
for its models, with no model call, and keeps them for the model picker. A gateway
that doesn't list its models keeps the ones you typed.

The key goes in ~/.omni/credentials and can't be read back. "add" and "key" ask for
it at the terminal, or read it from stdin. It's never an argument, which other
programs can see. A key doesn't follow a gateway to another server: "change" to a new
address drops it, so run "key" again.

"certs" gives a gateway its own CA bundle, for a company that runs its own
certificate authority, and a client certificate and key, for one that asks for
mutual TLS. This command reads the files and sends what's in them: the daemon keeps
a copy in ~/.omni, which no session can read, and never sends it back. The CA is
trusted for this gateway alone. A key with a passphrase isn't taken. Run "certs"
again with the new files to rotate them: open sessions present the new certificate
on their next connection. Like a key, they don't follow a gateway to another server.

"remove", "use --none" and a new address stop open sessions too: nothing more goes
to the gateway, and a session's next message is refused and says why.

FLAGS
    --url <url>            the address before /v1
    --style <style>        the gateway's default API style: anthropic (the default) or
                           openai, which is the Responses API
    --auth <scheme>        how an Anthropic-style gateway takes a key: x-api-key (the
                           default) or bearer
    --header "Name: value" a routing header, not a credential; can repeat
    --model <model>        a model, if the gateway can't list them; can repeat
    --key-helper <path>    a program that prints a short-lived key, instead of a key
    --helper-arg <arg>     an argument for it; can repeat
    --no-key               no key: a server on this machine, or a gateway that
                           takes only a client certificate
    --ca <file>            a PEM bundle of CA certificates to trust for this gateway
    --cert <file>          a PEM client certificate, then any intermediates
    --cert-key <file>      its PEM private key, with no passphrase
    --no-ca, --no-cert     take the CA bundle, or the client certificate, away
    --json                 the daemon's answer, on one line

A key you save for a gateway is used. A gateway with a key helper or a client
certificate stays saved and isn't called unless native.allow_real_credentials is on
in omni.conf, and "omni gateway test" says when that's why.
`

// gatewayFlags is what add, change, test and use take.
type gatewayFlags struct {
	save    api.GatewaySaveParams
	model   string
	none    bool
	noKey   bool
	asJSON  bool
	words   []string
	helping bool
	ca      string
	cert    string
	certKey string
	noCA    bool
	noCert  bool
}

func parseGatewayFlags(raw []string) (*gatewayFlags, error) {
	f := &gatewayFlags{}
	for i := 0; i < len(raw); i++ {
		arg := raw[i]
		name, value, inline := strings.Cut(arg, "=")
		if !strings.HasPrefix(arg, "--") {
			name, inline = arg, false
		}
		next := func() (string, error) {
			if inline {
				return value, nil
			}
			if i+1 >= len(raw) {
				return "", fmt.Errorf("%s takes a value", name)
			}
			i++
			return raw[i], nil
		}
		var err error
		switch name {
		case "--json":
			f.asJSON = true
		case "--help", "-h":
			f.helping = true
		case "--none":
			f.none = true
		case "--no-key":
			f.noKey = true
		case "--no-ca":
			f.noCA = true
		case "--no-cert":
			f.noCert = true
		case "--ca":
			f.ca, err = next()
		case "--cert":
			f.cert, err = next()
		case "--cert-key":
			f.certKey, err = next()
		case "--url":
			f.save.URL, err = next()
		case "--style":
			f.save.APIStyle, err = next()
		case "--auth":
			f.save.AuthScheme, err = next()
		case "--key-helper":
			var path string
			path, err = next()
			f.save.Helper = append([]string{path}, f.save.Helper...)
		case "--helper-arg":
			var a string
			a, err = next()
			f.save.Helper = append(f.save.Helper, a)
		case "--header":
			var h string
			h, err = next()
			f.save.Headers = append(f.save.Headers, h)
		case "--model":
			var m string
			m, err = next()
			f.model = m
			f.save.Models = append(f.save.Models, m)
		case "--key":
			return nil, fmt.Errorf("a key is never an argument, which other programs can see: it's asked for, or read from stdin")
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, fmt.Errorf("unknown gateway argument %q", arg)
			}
			f.words = append(f.words, arg)
		}
		if err != nil {
			return nil, err
		}
	}
	return f, nil
}

func runGateway(inv *Invocation) int {
	f, err := parseGatewayFlags(inv.SubcommandArgs)
	if err != nil {
		return usageErr(gatewayHelp, "%v", err)
	}
	if f.helping {
		fmt.Fprint(os.Stdout, gatewayHelp)
		return exitOK
	}
	if len(f.words) == 0 {
		return listGateways(f.asJSON)
	}
	verb, names := f.words[0], f.words[1:]
	if verb == "use" && f.none && len(names) == 0 {
		return useGateway(f, "")
	}
	if len(names) != 1 {
		return usageErr(gatewayHelp, "gateway %s takes one name", verb)
	}
	switch verb {
	case "add":
		return saveGateway(f, names[0], false)
	case "change":
		return saveGateway(f, names[0], true)
	case "key":
		return setGatewayKey(f, names[0])
	case "certs":
		return setGatewayCerts(f, names[0])
	case "test":
		return testGateway(f, names[0])
	case "refresh":
		return refreshGateway(f, names[0])
	case "use":
		return useGateway(f, names[0])
	case "remove":
		var status api.StatusResult
		if err := setupCall("gateway.remove", api.GatewayRef{Name: names[0]}, &status); err != nil {
			return report(err)
		}
		if f.asJSON {
			return printJSON(status)
		}
		fmt.Fprintf(os.Stdout, "removed %s and its key. Open sessions send nothing more to it: their next message is refused, and says why.\n", cell(names[0]))
		return exitOK
	}
	return usageErr(gatewayHelp, "unknown gateway command %q", verb)
}

func saveGateway(f *gatewayFlags, name string, replace bool) int {
	p := f.save
	p.Name, p.Replace = name, replace
	if p.APIStyle == "" {
		p.APIStyle = "anthropic"
	}
	if p.URL == "" {
		return usageErr(gatewayHelp, "gateway %s needs --url", f.words[0])
	}
	key := ""
	switch {
	case f.noKey:
		p.Credential = api.CredentialNone
	case len(p.Helper) > 0:
		p.Credential = api.CredentialHelper
	case !replace:
		// Before anything is saved, so stopping here leaves nothing half done.
		p.Credential = api.CredentialKey
		var err error
		if key, err = readKey(); err != nil {
			errorf("the key can't be read: %v", err)
			return exitUnavailable
		}
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	var got api.Gateway
	if err := d.call(ctx, "gateway.save", p, &got); err != nil {
		return report(err)
	}
	if key != "" {
		if err := d.call(ctx, "gateway.setKey", api.GatewayKeyParams{Name: name, Key: key}, &got); err != nil {
			errorf("%s was saved with no key: run omni gateway key %s", cell(name), cell(name))
			return report(err)
		}
	}
	if f.asJSON {
		return printJSON(got)
	}
	if got.Credential == api.CredentialKey && !got.KeySaved {
		fmt.Fprintf(os.Stderr, "omni: %s has no key: run omni gateway key %s\n", cell(got.Name), cell(got.Name))
	}
	fmt.Fprintf(os.Stdout, "saved %s. Nothing goes there until you run: omni gateway use %s\n", cell(got.Name), cell(got.Name))
	return exitOK
}

func setGatewayKey(f *gatewayFlags, name string) int {
	key, err := readKey()
	if err != nil {
		errorf("the key can't be read: %v", err)
		return exitUnavailable
	}
	var got api.Gateway
	if err := setupCall("gateway.setKey", api.GatewayKeyParams{Name: name, Key: key}, &got); err != nil {
		return report(err)
	}
	if f.asJSON {
		return printJSON(got)
	}
	fmt.Fprintf(os.Stdout, "saved the key for %s\n", cell(got.Name))
	return exitOK
}

// setGatewayCerts reads the files a person named, here, and sends what's in them. The
// daemon never opens a path a client chose.
func setGatewayCerts(f *gatewayFlags, name string) int {
	p := api.GatewayCertsParams{Name: name, RemoveCA: f.noCA, RemoveClientCert: f.noCert}
	if (f.cert == "") != (f.certKey == "") {
		return usageErr(gatewayHelp, "--cert and --cert-key go together")
	}
	if f.ca == "" && f.cert == "" && !f.noCA && !f.noCert {
		return usageErr(gatewayHelp, "gateway certs needs --ca, --cert and --cert-key, --no-ca or --no-cert")
	}
	for _, file := range []struct {
		path string
		into *string
		what string
	}{{f.ca, &p.CA, "the CA bundle"}, {f.cert, &p.ClientCert, "the client certificate"}, {f.certKey, &p.ClientKey, "the key"}} {
		if file.path == "" {
			continue
		}
		data, err := readCertFile(file.path)
		if err != nil {
			errorf("%s can't be read: %v", file.what, err)
			return exitUnavailable
		}
		*file.into = data
	}
	var got api.Gateway
	if err := setupCall("gateway.setCerts", p, &got); err != nil {
		return report(err)
	}
	if f.asJSON {
		return printJSON(got)
	}
	var has []string
	if got.CA {
		has = append(has, "its own CA bundle")
	}
	if got.ClientCert {
		has = append(has, "a client certificate")
	}
	if len(has) == 0 {
		has = append(has, "no certificates of its own")
	}
	fmt.Fprintf(os.Stdout, "%s has %s. Check it with: omni gateway test %s\n", cell(got.Name), strings.Join(has, " and "), cell(got.Name))
	return exitOK
}

func readCertFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return "", err
	}
	if len(data) > 1<<20 {
		return "", fmt.Errorf("it's too big to be one")
	}
	return string(data), nil
}

func readKey() (string, error) {
	key, err := keyFromInput()
	return strings.TrimSpace(key), err
}

func keyFromInput() (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "Key: ")
		data, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(data), err
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	return string(data), err
}

func testGateway(f *gatewayFlags, name string) int {
	var got api.GatewayTestResult
	if err := setupCall("gateway.test", api.GatewayTestParams{Name: name, Model: f.model}, &got); err != nil {
		return report(err)
	}
	if f.asJSON {
		printJSON(got)
	} else if got.OK {
		fmt.Fprintf(os.Stdout, "%s works: %s answered\n", cell(name), cell(got.Model))
		if got.Listed {
			fmt.Fprintf(os.Stdout, "%d models listed. See them with: omni models\n", len(got.Models))
		}
	}
	if got.OK {
		return exitOK
	}
	if !f.asJSON {
		errorf("%s", cell(got.Problem))
	}
	return exitUnavailable
}

func refreshGateway(f *gatewayFlags, name string) int {
	var got api.GatewayRefreshResult
	if err := setupCall("gateway.refresh", api.GatewayRef{Name: name}, &got); err != nil {
		return report(err)
	}
	if f.asJSON {
		printJSON(got)
	}
	switch {
	case got.Listed:
		if !f.asJSON {
			fmt.Fprintf(os.Stdout, "%s listed %d models. See them with: omni models\n", cell(name), len(got.Models))
		}
		return exitOK
	case got.ReasonCode == api.ListNoList:
		if !f.asJSON {
			fmt.Fprintln(os.Stdout, cell(got.Problem))
		}
		return exitOK
	}
	if !f.asJSON {
		errorf("%s", cell(got.Problem))
	}
	return exitUnavailable
}

func useGateway(f *gatewayFlags, name string) int {
	var status api.StatusResult
	if err := setupCall("gateway.select", api.GatewaySelectParams{Name: name, Model: f.model}, &status); err != nil {
		return report(err)
	}
	if f.asJSON {
		return printJSON(status)
	}
	if status.Destination != nil {
		fmt.Fprintln(os.Stdout, cell(status.Destination.Text))
	} else {
		fmt.Fprintln(os.Stdout, "no gateway selected")
	}
	if name == "" {
		fmt.Fprintln(os.Stdout, "Open sessions on it send nothing more: their next message is refused, and says why.")
	}
	if status.Model.Problem != "" {
		fmt.Fprintf(os.Stderr, "omni: it can't run yet: %s\n", cell(status.Model.Problem))
	}
	return exitOK
}

func listGateways(asJSON bool) int {
	var got api.GatewayListResult
	if err := setupCall("gateway.list", api.Empty{}, &got); err != nil {
		return report(err)
	}
	if asJSON {
		return printJSON(got)
	}
	if got.Problem != "" {
		errorf("%s", cell(got.Problem))
	}
	if len(got.Gateways) == 0 && got.Problem == "" {
		fmt.Fprintln(os.Stdout, "no gateways: add one with omni gateway add")
	} else {
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tHOST\tSTYLE\tKEY\tSTATE\tSELECTED")
		for _, g := range got.Gateways {
			selected := ""
			if g.Selected {
				selected = "yes"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", cell(g.Name), cell(g.Host), cell(g.APIStyle), cell(g.Credential), cell(g.State), selected)
		}
		w.Flush()
	}
	if got.Destination != nil {
		fmt.Fprintf(os.Stdout, "\n%s\n", cell(got.Destination.Text))
	}
	if got.Locked != "" {
		fmt.Fprintf(os.Stderr, "omni: %s\n", got.Locked)
	}
	return exitOK
}
