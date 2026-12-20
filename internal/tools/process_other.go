//go:build !unix

package tools

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

var errNoSessions = fmt.Errorf("running commands is not supported on %s", runtime.GOOS)

// setSession refuses: a command that can't be killed as a group can't run.
func setSession(*exec.Cmd) error { return errNoSessions }

type terminal struct{}

func openTerminal() (*terminal, error)     { return nil, errNoSessions }
func (*terminal) name() string             { return "" }
func (*terminal) release()                 {}
func holdTerminal(f *os.File, _, _ string) { f.Close() }

func startTTY(*exec.Cmd, *terminal) (*os.File, error) { return nil, errNoSessions }

func exitSignal(*os.ProcessState) string { return "" }

func signalGroup(int, syscall.Signal) error { return errNoSessions }

func signalProcess(int, syscall.Signal) error { return errNoSessions }

func parseSignal(string) (syscall.Signal, bool) { return 0, false }

func groupAlive(int) bool { return false }

func processStart(int) (string, error) { return "", errNoSessions }

const startsRepeat = true

func bootID() (string, error) { return "", errNoSessions }

func processTable() ([]proc, error) { return nil, errNoSessions }
