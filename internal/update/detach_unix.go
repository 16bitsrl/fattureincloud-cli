//go:build !windows

package update

import "syscall"

// detached puts the check in its own session: the terminal's Ctrl-C and
// hangup do not reach it.
func detached() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
