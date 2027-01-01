//go:build darwin

package main

import "syscall"

const ptDenyAttach = 31

// hardenProcess disables core dumps and blocks debugger attachment on macOS.
func hardenProcess() error {
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0}); err != nil {
		return err
	}
	if _, _, e := syscall.RawSyscall(syscall.SYS_PTRACE, ptDenyAttach, 0, 0); e != 0 {
		return e
	}
	return nil
}
