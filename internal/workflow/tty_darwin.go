//go:build darwin

package workflow

import (
	"syscall"
	"unsafe"
)

func isTerminal(fd uintptr) bool {
	var termios syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(0x40487413), uintptr(unsafe.Pointer(&termios)))
	return errno == 0
}
