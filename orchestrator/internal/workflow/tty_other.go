//go:build !darwin && !linux

package workflow

func isTerminal(fd uintptr) bool { return false }
