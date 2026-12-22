//go:build linux

package acp

import "syscall"

// procAttr starts the agent in its own process group (so Close can stop it and
// everything it started) and has the kernel kill it if the bot dies without
// closing it, so a crashed or killed bot does not leave agents running.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
