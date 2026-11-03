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
    omni gateway test <name> [--model <model>]
    omni gateway use <name> [--model <model>]
    omni gateway use --none
    omni gateway remove <name>

A gateway is somewhere omni's own sessions can send prompts. Adding one sends
nothing and selects nothing. "test" makes one small call, and "use" sends new
sessions there. Claude Code and Codex aren't affected.

The key goes in ~/.omni/credentials and can't be read back. "add" and "key" ask for
it at the terminal, or read it from stdin. It's never an argument, which other
programs can see. A key doesn't follow a gateway to another server: "change" to a new
address drops it, so run "key" again.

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
    --no-key               a server on this machine that takes no key
    --json                 the daemon's answer, on one line

While omni is holding real credentials, a gateway that takes a key stays saved and
isn't called. "omni gateway test" says when that's why.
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
		return usageError(gatewayHelp, "%v", err)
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
		return usageError(gatewayHelp, "gateway %s takes one name", verb)
	}
	switch verb {
	case "add":
		return saveGateway(f, names[0], false)
	case "change":
		return saveGateway(f, names[0], true)
	case "key":
		return setGatewayKey(f, names[0])
	case "test":
		return testGateway(f, names[0])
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
	return usageError(gatewayHelp, "unknown gateway command %q", verb)
}

func saveGateway(f *gatewayFlags, name string, replace bool) int {
	p := f.save
	p.Name, p.Replace = name, replace
	if p.APIStyle == "" {
		p.APIStyle = "anthropic"
	}
	if p.URL == "" {
		return usageError(gatewayHelp, "gateway %s needs --url", f.words[0])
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
			errorf("the key can't be read: %v\n", err)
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
			errorf("%s was saved with no key: run omni gateway key %s\n", cell(name), cell(name))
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
		errorf("the key can't be read: %v\n", err)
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
		errorf("%s\n", cell(got.Problem))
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
		errorf("%s\n", cell(got.Problem))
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
