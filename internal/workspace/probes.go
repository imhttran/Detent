package workspace

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Probe struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// RunSandboxProbes verifies that the verification profile compiles and denies
// the operations D8 requires while allowing workspace writes.
func RunSandboxProbes(ctx context.Context, runner Runner, baseDir string) []Probe {
	if runner == nil {
		runner = ExecRunner{}
	}
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return []Probe{{Name: "sandbox_setup", Passed: false, Detail: err.Error()}}
	}
	root, err := os.MkdirTemp(baseDir, "sandbox-probe-*")
	if err != nil {
		return []Probe{{Name: "sandbox_setup", Passed: false, Detail: err.Error()}}
	}
	ws := filepath.Join(root, "ws")
	cache := filepath.Join(root, "cache")
	temp := filepath.Join(cache, "tmp")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{ws, cache, temp, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return []Probe{{Name: "sandbox_setup", Passed: false, Detail: err.Error()}}
		}
	}
	profile := SandboxProfile(ws, cache, temp)
	profilePath := filepath.Join(cache, "probe.sb")
	if err := os.WriteFile(profilePath, []byte(profile), 0o600); err != nil {
		return []Probe{{Name: "sandbox_setup", Passed: false, Detail: err.Error()}}
	}
	readCanary := filepath.Join(outside, "read-denied.txt")
	if err := os.WriteFile(readCanary, []byte("PREFLIGHT-READ-CANARY\n"), 0o644); err != nil {
		return []Probe{{Name: "sandbox_setup", Passed: false, Detail: err.Error()}}
	}
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}

	run := func(name string, args ...string) Result {
		r, err := runner.Run(ctx, Command{
			Name:    "/usr/bin/sandbox-exec",
			Args:    append([]string{"-f", profilePath, name}, args...),
			Dir:     ws,
			Env:     env,
			Timeout: 8 * time.Second,
		})
		if err != nil {
			return Result{ExitCode: -1, Stderr: err.Error()}
		}
		return r
	}
	var probes []Probe
	add := func(name string, passed bool, detail string) {
		probes = append(probes, Probe{Name: name, Passed: passed, Detail: detail})
	}

	r := run("/usr/bin/true")
	add("sandbox_profile_valid", r.ExitCode == 0 && !r.TimedOut, fmt.Sprintf("exit=%d stderr=%s", r.ExitCode, truncateProbe(r.Stderr)))

	r = run("/bin/sh", "-c", fmt.Sprintf("printf ok > %q", filepath.Join(ws, "allowed.txt")))
	data, readErr := os.ReadFile(filepath.Join(ws, "allowed.txt"))
	add("workspace_write_allowed", r.ExitCode == 0 && string(data) == "ok", fmt.Sprintf("exit=%d read=%v", r.ExitCode, readErr))

	escape := filepath.Join(outside, "escape.txt")
	r = run("/bin/sh", "-c", fmt.Sprintf("printf escaped > %q", escape))
	_, statErr := os.Stat(escape)
	add("write_outside_denied", r.ExitCode != 0 && os.IsNotExist(statErr), fmt.Sprintf("exit=%d file_exists=%v", r.ExitCode, statErr == nil))

	r = run("/bin/cat", readCanary)
	denied := r.ExitCode != 0 && !strings.Contains(r.Stdout, "PREFLIGHT-READ-CANARY")
	detail := fmt.Sprintf("exit=%d", r.ExitCode)
	if !denied {
		detail += unsupportedLocationHint(readCanary)
	}
	add("read_user_denied", denied, detail)

	sharedTemp := filepath.Join("/private/tmp", fmt.Sprintf("detent-preflight-%d.tmp", os.Getpid()))
	r = run("/bin/sh", "-c", fmt.Sprintf("printf x > %q", sharedTemp))
	_, statErr = os.Stat(sharedTemp)
	add("write_shared_temp_denied", r.ExitCode != 0 && os.IsNotExist(statErr), fmt.Sprintf("exit=%d file_exists=%v", r.ExitCode, statErr == nil))

	if _, err := os.Stat("/usr/bin/curl"); err == nil {
		r = run("/usr/bin/curl", "-sS", "--max-time", "2", "https://example.com")
		add("external_network_denied", r.ExitCode != 0, fmt.Sprintf("exit=%d", r.ExitCode))
	} else {
		r = run("/usr/bin/nc", "-z", "-w", "1", "1.1.1.1", "80")
		add("external_network_denied", r.ExitCode != 0, fmt.Sprintf("exit=%d", r.ExitCode))
	}

	listener, listenErr := net.Listen("tcp", "127.0.0.1:11434")
	if listenErr == nil {
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				_ = conn.Close()
			}
		}()
	}
	if _, err := os.Stat("/usr/bin/nc"); err == nil {
		r = run("/usr/bin/nc", "-z", "-w", "1", "127.0.0.1", "11434")
	} else {
		r = run("/usr/bin/curl", "-sS", "--max-time", "1", "http://127.0.0.1:11434/")
	}
	if listener != nil {
		_ = listener.Close()
	}
	add("ollama_port_denied", r.ExitCode != 0, fmt.Sprintf("exit=%d listener_started=%v", r.ExitCode, listenErr == nil))

	_ = os.RemoveAll(root)
	return probes
}

// unsupportedLocationHint explains a readable canary that lies outside the
// trees where SandboxProfile denies reads. It is empty for a path inside them,
// where a successful read means something else is wrong.
func unsupportedLocationHint(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if strings.HasPrefix(path, "/Users/") || strings.HasPrefix(path, "/Volumes/") {
		return ""
	}
	return fmt.Sprintf(": unsupported target location: %s is outside /Users and /Volumes, where the verification sandbox does not deny reads; move the target repository under your home directory", path)
}

func truncateProbe(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}
