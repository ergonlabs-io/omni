package main

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/profile"
)

func TestExperimentalCommandsAreHiddenUnlessAskedFor(t *testing.T) {
	t.Setenv(experimentalEnv, "")
	help := helpText()
	for name := range experimentalCommands {
		if !profile.IsReserved(name) {
			t.Errorf("%s isn't reserved, so it would be taken for an agent", name)
		}
		if strings.Contains(help, "\n    "+name+" ") {
			t.Errorf("--help lists %s", name)
		}
		if code := runSubcommand(&Invocation{Subcommand: name, SubcommandArgs: []string{"--help"}}); code != exitUsage {
			t.Errorf("omni %s --help ran, exit %d", name, code)
		}
	}

	t.Setenv(experimentalEnv, "1")
	help = helpText()
	for name := range experimentalCommands {
		if !strings.Contains(help, "\n    "+name+" ") {
			t.Errorf("--help doesn't list %s with %s=1", name, experimentalEnv)
		}
		if code := runSubcommand(&Invocation{Subcommand: name, SubcommandArgs: []string{"--help"}}); code != exitOK {
			t.Errorf("omni %s --help with %s=1 exited %d", name, experimentalEnv, code)
		}
	}
}
