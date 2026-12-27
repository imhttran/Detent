//go:build !darwin && !linux

package workspace

import (
	"fmt"
	"runtime"
)

func sandboxBackendID() string {
	return "unsupported-" + runtime.GOOS + "-" + runtime.GOARCH
}

func sandboxProfileFor(_, _, _ string) string { return "" }

func sandboxWrappedCommand(_ string, _ []string, _ string, _ ...string) (Command, error) {
	return Command{}, fmt.Errorf("verification sandbox is unsupported on %s/%s; supported platforms are macOS Seatbelt and Linux Landlock (amd64/arm64)", runtime.GOOS, runtime.GOARCH)
}

func sandboxCommandParts(Command) (string, string, []string, error) {
	return "", "", nil, fmt.Errorf("verification sandbox is unsupported on %s/%s", runtime.GOOS, runtime.GOARCH)
}

func sandboxSupported() error {
	return fmt.Errorf("verification sandbox is unsupported on %s/%s; supported platforms are macOS Seatbelt and Linux Landlock (amd64/arm64)", runtime.GOOS, runtime.GOARCH)
}

func checkExecutableAllowed(_ *Sandbox, _ string) error { return nil }

func unsupportedLocationHint(string) string { return "" }

func sharedTempProbePath() string { return "/tmp" }
