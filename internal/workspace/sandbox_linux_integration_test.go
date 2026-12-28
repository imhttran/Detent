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

func TestLinuxSandboxDeniesMetadataMutationOutsideRoots(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run Linux sandbox integration tests")
	}
	if err := SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	_, target, ws := createSandboxIntegrationWorkspace(t, "sandbox-metadata")
	outside := filepath.Join(target, "operator-owned.txt")
	writeTargetFile(t, target, "operator-owned.txt", "x", 0o644)
	past := time.Unix(946684800, 0)
	if err := os.Chtimes(outside, past, past); err != nil {
		t.Fatal(err)
	}
	sb, err := NewSandbox(ws)
	if err != nil {
		t.Fatalf("sandbox: %v", err)
	}
	ctx := context.Background()
	for _, argv := range [][]string{
		{"/bin/chmod", "000", outside},
		{"/usr/bin/touch", "-t", "202001010000", outside},
	} {
		res, err := sb.RunVerify(ctx, 30*time.Second, argv[0], argv[1:]...)
		if err != nil || res.ExitCode == 0 {
			t.Fatalf("%v inside the sandbox: res=%+v err=%v", argv, res, err)
		}
	}
	// An fd opened with access mode 3 asks Landlock for no right; fchmod on it
	// must still fail.
	if python, err := sb.ResolveExecutable("python3"); err == nil {
		script := "import os,sys; fd=os.open(sys.argv[1],3); os.fchmod(fd,0)"
		res, err := sb.RunVerify(ctx, 30*time.Second, python, "-c", script, outside)
		if err != nil || res.ExitCode == 0 {
			t.Fatalf("fchmod on an access-mode-3 fd: res=%+v err=%v", res, err)
		}
	}
	if python, err := sb.ResolveExecutable("python3"); err == nil {
		script := "import os,sys,fcntl,struct; fd=os.open(sys.argv[1],3); fcntl.ioctl(fd,0x40086602,struct.pack('l',0x80))"
		res, err := sb.RunVerify(ctx, 30*time.Second, python, "-c", script, outside)
		if err != nil || res.ExitCode == 0 || !strings.Contains(res.Stderr, "Operation not permitted") {
			t.Fatalf("FS_IOC_SETFLAGS on an access-mode-3 fd: res=%+v err=%v", res, err)
		}
	}
	info, err := os.Stat(outside)
	if err != nil || info.Mode().Perm() != 0o644 || !info.ModTime().Equal(past) {
		t.Fatalf("outside file metadata changed: %v %v", info, err)
	}
}
