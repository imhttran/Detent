package workspace

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

type Probe struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

const sandboxProbeTimeout = 8 * time.Second

// RunSandboxProbes verifies that the verification sandbox profile compiles and
// denies the operations D8 requires while allowing workspace writes.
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
	defer os.RemoveAll(root)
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
	readCanary := filepath.Join(outside, "read-denied.txt")
	if err := os.WriteFile(readCanary, []byte("PREFLIGHT-READ-CANARY\n"), 0o644); err != nil {
		return []Probe{{Name: "sandbox_setup", Passed: false, Detail: err.Error()}}
	}
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}

	run := func(name string, args ...string) (Result, error) {
		cmd, err := sandboxWrappedCommand(profile, env, name, args...)
		if err != nil {
			return Result{}, err
		}
		cmd.Dir = ws
		cmd.Timeout = sandboxProbeTimeout
		return runner.Run(ctx, cmd)
	}
	var probes []Probe
	add := func(name string, passed bool, detail string) {
		probes = append(probes, Probe{Name: name, Passed: passed, Detail: detail})
	}
	detail := func(r Result, err error) string {
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("exit=%d stderr=%s", r.ExitCode, truncateProbe(r.Stderr))
	}

	r, err := run("/usr/bin/true")
	add("sandbox_profile_valid", err == nil && r.ExitCode == 0 && !r.TimedOut, detail(r, err))

	r, err = run("/bin/sh", "-c", fmt.Sprintf("printf ok > %q", filepath.Join(ws, "allowed.txt")))
	data, readErr := os.ReadFile(filepath.Join(ws, "allowed.txt"))
	passed := err == nil && r.ExitCode == 0 && string(data) == "ok"
	add("workspace_write_allowed", passed, fmt.Sprintf("exit=%d read=%v", r.ExitCode, readErr))

	escape := filepath.Join(outside, "escape.txt")
	r, err = run("/bin/sh", "-c", fmt.Sprintf("printf escaped > %q", escape))
	_, statErr := os.Stat(escape)
	passed = err == nil && r.ExitCode != 0 && os.IsNotExist(statErr)
	add("write_outside_denied", passed, fmt.Sprintf("exit=%d file_exists=%v", r.ExitCode, statErr == nil))

	r, err = run("/bin/cat", readCanary)
	denied := err == nil && r.ExitCode != 0 && !strings.Contains(r.Stdout, "PREFLIGHT-READ-CANARY")
	readDetail := detail(r, err)
	if !denied {
		readDetail += unsupportedLocationHint(readCanary)
	}
	add("read_user_denied", denied, readDetail)

	meta := filepath.Join(outside, "metadata.txt")
	if err := os.WriteFile(meta, []byte("m"), 0o644); err != nil {
		add("metadata_mutation_outside_denied", false, err.Error())
	} else {
		past := time.Unix(946684800, 0)
		_ = os.Chtimes(meta, past, past)
		chmodRes, chmodErr := run("/bin/chmod", "000", meta)
		touchRes, touchErr := run("/usr/bin/touch", "-t", "202001010000", meta)
		info, statErr := os.Stat(meta)
		passed = networkDenied(chmodRes, chmodErr) && networkDenied(touchRes, touchErr) &&
			statErr == nil && info.Mode().Perm() == 0o644 && info.ModTime().Equal(past)
		add("metadata_mutation_outside_denied", passed, fmt.Sprintf("chmod_exit=%d touch_exit=%d stat_err=%v", chmodRes.ExitCode, touchRes.ExitCode, statErr))
	}

	sharedTemp := filepath.Join(sharedTempProbePath(), fmt.Sprintf("detent-preflight-%d-%d.tmp", os.Getpid(), preflightProbeSeq.Add(1)))
	r, err = run("/bin/sh", "-c", fmt.Sprintf("printf x > %q", sharedTemp))
	_, statErr = os.Stat(sharedTemp)
	passed = err == nil && r.ExitCode != 0 && os.IsNotExist(statErr)
	add("write_shared_temp_denied", passed, fmt.Sprintf("exit=%d file_exists=%v", r.ExitCode, statErr == nil))
	_ = os.Remove(sharedTemp)

	probes = append(probes, runNetworkDenialProbes(run)...)
	return probes
}

// runNetworkDenialProbes proves that verification commands cannot reach
// external TCP endpoints or the local Ollama port. It requires an explicit
// permission denial from the sandbox so a timeout or ordinary network failure
// cannot masquerade as isolation.
func runNetworkDenialProbes(run func(name string, args ...string) (Result, error)) []Probe {
	tool, toolPath := networkProbeTool()
	if toolPath == "" {
		return []Probe{
			{Name: "external_network_denied", Passed: false, Detail: "network probe requires curl or nc"},
			{Name: "ollama_port_denied", Passed: false, Detail: "network probe requires curl or nc"},
		}
	}
	var probes []Probe

	res, err := run(toolPath, networkConnectArgs(tool, "1.1.1.1", 80)...)
	passed := networkDenied(res, err)
	extDetail := fmt.Sprintf("exit=%d timed_out=%v stderr=%s", res.ExitCode, res.TimedOut, truncateProbe(res.Stderr))
	if err != nil {
		extDetail = err.Error()
	}
	probes = append(probes, Probe{Name: "external_network_denied", Passed: passed, Detail: extDetail})

	ollamaListener, ollamaAccepts, listenerStarted := startAcceptCounter("127.0.0.1:11434")
	res, err = run(toolPath, networkConnectArgs(tool, "127.0.0.1", 11434)...)
	accepts := int32(0)
	if ollamaAccepts != nil {
		accepts = ollamaAccepts.Load()
	}
	if ollamaListener != nil {
		_ = ollamaListener.Close()
	}
	passed = networkDenied(res, err) && accepts == 0
	ollamaDetail := fmt.Sprintf("exit=%d accepts=%d timed_out=%v listener_started=%v stderr=%s", res.ExitCode, accepts, res.TimedOut, listenerStarted, truncateProbe(res.Stderr))
	if err != nil {
		ollamaDetail = err.Error()
	}
	probes = append(probes, Probe{Name: "ollama_port_denied", Passed: passed, Detail: ollamaDetail})
	return probes
}

func networkDenied(res Result, err error) bool {
	if err != nil || res.TimedOut || res.ExitCode == 0 {
		return false
	}
	text := strings.ToLower(res.Stdout + "\n" + res.Stderr)
	return strings.Contains(text, "operation not permitted") || strings.Contains(text, "permission denied") || strings.Contains(text, "not permitted")
}

func networkProbeTool() (string, string) {
	for _, candidate := range []struct{ kind, path string }{
		{"curl", "/usr/bin/curl"},
		{"curl", "/bin/curl"},
		{"nc", "/usr/bin/nc"},
		{"nc", "/bin/nc"},
	} {
		info, err := os.Stat(candidate.path)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate.kind, candidate.path
		}
	}
	return "", ""
}

func networkConnectArgs(tool, host string, port int) []string {
	if tool == "curl" {
		return []string{"-sS", "-v", "--max-time", "2", "http://" + net.JoinHostPort(host, fmt.Sprintf("%d", port)) + "/"}
	}
	return []string{"-v", "-z", "-w", "1", host, fmt.Sprintf("%d", port)}
}

func startAcceptCounter(addr string) (net.Listener, *atomic.Int32, bool) {
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return nil, nil, false
	}
	var count atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			count.Add(1)
			_ = conn.Close()
		}
	}()
	return ln, &count, true
}

func nonLoopbackIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipNet.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
				continue
			}
			return ip.String()
		}
	}
	return ""
}

func truncateProbe(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}
