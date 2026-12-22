//go:build !linux

package acp

import "syscall"

// procAttr starts the agent in its own process group, so Close can stop it and
// everything it started.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
