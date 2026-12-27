//go:build linux

package workspace

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLinuxSandboxProcAndSecretIsolation(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run Linux sandbox integration tests")
	}
	if err := SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	_, _, ws := createSandboxIntegrationWorkspace(t, "sandbox-proc")
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	const secret = "DETENT-SANDBOX-ENV-SECRET-4f13a9"
	t.Setenv("DETENT_SANDBOX_TEST_SECRET", secret)
	environ := fmt.Sprintf("/proc/%d/environ", os.Getpid())
	res, err := sb.RunVerify(context.Background(), 30*time.Second, "/bin/cat", environ)
	if err != nil {
		t.Fatalf("sandboxed proc read: %v", err)
	}
	if res.ExitCode == 0 || strings.Contains(res.Stdout, secret) {
		t.Fatalf("parent process environment was readable: exit=%d stdout=%q", res.ExitCode, res.Stdout)
	}
}

func TestLinuxSandboxUDPAndToolchain(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run Linux sandbox integration tests")
	}
	if err := SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	_, _, ws := createSandboxIntegrationWorkspace(t, "sandbox-udp")
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	ctx := context.Background()
	python, err := sb.ResolveExecutable("python3")
	if err != nil {
		t.Skipf("python3 is not on the sandbox PATH: %v", err)
	}
	if err := sb.CheckExecutable(ctx, python); err != nil {
		t.Fatalf("python3 not executable in sandbox: %v", err)
	}
	res, err := sb.RunVerify(ctx, 30*time.Second, python, "-c", "print('toolchain-ok')")
	if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, "toolchain-ok") {
		t.Fatalf("python3 in sandbox: res=%+v err=%v", res, err)
	}
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("udp listener: %v", err)
	}
	defer conn.Close()
	port := conn.LocalAddr().(*net.UDPAddr).Port
	script := "import socket; s=socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.sendto(b'probe', ('127.0.0.1', " + strconv.Itoa(port) + "))"
	res, err = sb.RunVerify(ctx, 30*time.Second, python, "-c", script)
	if err != nil {
		t.Fatalf("sandboxed udp: %v", err)
	}
	if res.ExitCode == 0 {
		t.Fatalf("UDP send succeeded inside the Linux sandbox: %+v", res)
	}
	if err := conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 32)
	if n, _, err := conn.ReadFrom(buf); err == nil {
		t.Fatalf("UDP datagram escaped the Linux sandbox: %q", buf[:n])
	}
}

func TestLinuxSandboxCheckExecutableRejectsOutsidePath(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run Linux sandbox integration tests")
	}
	if err := SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	_, target, ws := createSandboxIntegrationWorkspace(t, "sandbox-exec-check")
	writeTargetFile(t, target, "outside-tool.sh", "#!/bin/sh\nexit 0\n", 0o755)
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	if err := sb.CheckExecutable(context.Background(), filepath.Join(target, "outside-tool.sh")); err == nil || !strings.Contains(err.Error(), "outside the Linux sandbox readable roots") {
		t.Fatalf("CheckExecutable outside roots = %v, want readable-roots error", err)
	}
}
