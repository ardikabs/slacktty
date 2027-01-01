//go:build linux

package main

import "syscall"

// hardenProcess marks the process non-dumpable so same-UID child shells
// cannot read tokens from /proc/<pid>/environ or attach a debugger.
func hardenProcess() error {
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0); e != 0 {
		return e
	}
	return nil
}
