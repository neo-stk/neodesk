//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// terminate asks a process to end, as Node's child.kill() does.
func terminate(p *os.Process) error { return p.Signal(syscall.SIGTERM) }

// ownGroup starts cmd in a process group of its own, so a signal reaches
// what it starts too (go test's test binary).
func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// quitGroup has the Go programs of a process's group print their stacks
// and end.
func quitGroup(p *os.Process) error { return syscall.Kill(-p.Pid, syscall.SIGQUIT) }

func killGroup(p *os.Process) error { return syscall.Kill(-p.Pid, syscall.SIGKILL) }

// exitSignal is the name of the signal a process ended by, or "".
func exitSignal(e *exec.ExitError) string {
	ws, ok := e.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return ""
	}
	if name := unix.SignalName(ws.Signal()); name != "" {
		return name
	}
	return ws.Signal().String()
}
