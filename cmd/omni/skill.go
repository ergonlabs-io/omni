package main

import (
	"fmt"
	"io"
	"os"

	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// runSkill is omni skill, recorded skills (teach by demonstration). It is off unless
// native.recorded_skills is on in omni.conf, and then it says so and does nothing
// else: with it off, there is no practice browser, no skillrun session and no command.
// The commands that record, try and run a skill come with the recorded-skill store.
func runSkill(inv *Invocation) int {
	eff, err := loadHere("")
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	return skill(os.Stderr, eff.NativeRecordedSkills.V)
}

func skill(errOut io.Writer, on bool) int {
	if !on {
		fmt.Fprintf(errOut, "omni: %v.\n", skillrun.ErrOff)
		return exitConfig
	}
	fmt.Fprintln(errOut, "omni: recorded skills are on, but this build has no omni skill commands yet: recording, trying and running a skill come in a later release.")
	return exitUsage
}
