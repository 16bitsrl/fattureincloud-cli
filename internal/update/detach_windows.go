//go:build windows

package update

import "syscall"

// detachedProcess (DETACHED_PROCESS) starts the check without a console.
const detachedProcess = 0x00000008

// detached starts the check without a console and in its own process
// group: Ctrl-C in the terminal does not reach it.
func detached() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: detachedProcess | syscall.CREATE_NEW_PROCESS_GROUP, HideWindow: true}
}
