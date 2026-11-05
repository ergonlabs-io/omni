//go:build unix

package sandbox

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
)

// runBridge is the bridge. It says nothing of its own but why it couldn't start.
func runBridge(args []string) int {
	if len(args) < 4 || args[2] != "--" {
		fmt.Fprintln(os.Stderr, "omni: the network bridge was started wrongly")
		return 125
	}
	sock, addr, argv := args[0], args[1], args[3:]
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "omni: the network bridge couldn't start: %v\n", err)
		return 125
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go bridgeConn(c, sock)
		}
	}()
	path := argv[0]
	if !strings.Contains(path, "/") {
		if found, err := exec.LookPath(path); err == nil {
			path = found
		}
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Args[0] = argv[0]
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// A signal for the command is sent to its process group, which the bridge is in
	// as well, so the command has had it already. The bridge only waits. Caught, not
	// ignored, since a command would inherit what is ignored.
	sigs := make(chan os.Signal, 16)
	signal.Notify(sigs)
	go func() {
		for range sigs {
		}
	}()
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "omni: %v\n", err)
		return 127
	}
	_ = cmd.Wait()
	ws, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if ws.Signaled() {
		// End the way the command did, so whatever waits sees the same.
		signal.Reset(ws.Signal())
		_ = syscall.Kill(os.Getpid(), ws.Signal())
		return 128 + int(ws.Signal())
	}
	return ws.ExitStatus()
}

// bridgeConn passes one connection to the proxy and back.
func bridgeConn(c net.Conn, sock string) {
	up, err := net.Dial("unix", sock)
	if err != nil {
		c.Close()
		return
	}
	done := make(chan struct{}, 2)
	pass := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go pass(up, c)
	go pass(c, up)
	<-done
	<-done
	c.Close()
	up.Close()
}
