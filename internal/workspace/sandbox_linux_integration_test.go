//go:build linux

package workspace

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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

// TestLinuxSandboxDeniesTCPListen proves a sandboxed process cannot listen on
// TCP, including listen() on an unbound socket that makes the kernel assign a
// port without a Landlock-checked bind(), so an outside peer cannot connect.
func TestLinuxSandboxDeniesTCPListen(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run Linux sandbox integration tests")
	}
	if err := SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	_, _, ws := createSandboxIntegrationWorkspace(t, "sandbox-listen")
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
	// On a denial the script prints the errno and exits 7. If listen ever
	// succeeds, it reports the kernel-assigned port and accepts one connection
	// so the test can try the outside peer connection.
	const script = `import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
try:
    s.listen(1)
except OSError as e:
    print(f"listen-denied {e}", flush=True)
    sys.exit(7)
port = s.getsockname()[1]
print(f"listening {port}", flush=True)
s.settimeout(5)
try:
    conn, _ = s.accept()
except OSError as e:
    print(f"no-peer {e}", flush=True)
    sys.exit(8)
data = conn.recv(32)
conn.sendall(b"pong")
conn.close()
sys.exit(0 if data else 9)
`
	wrapped, err := sandboxWrappedCommand(sb.Profile, sb.CacheEnv(), python, "-c", script)
	if err != nil {
		t.Fatalf("wrap sandbox command: %v", err)
	}
	cmd := exec.Command(wrapped.Name, wrapped.Args...)
	cmd.Dir = ws.Dir
	cmd.Env = wrapped.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sandboxed python: %v", err)
	}
	lineCh := make(chan string, 1)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			lineCh <- scanner.Text()
		}
		close(lineCh)
		for scanner.Scan() {
		}
	}()
	waited := false
	var waitErr error
	wait := func() error {
		if waited {
			return waitErr
		}
		// Wait closes the StdoutPipe; let the reader finish first so output
		// written just before exit is not discarded.
		<-readerDone
		waited = true
		waitErr = cmd.Wait()
		return waitErr
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		wait()
	}()
	var line string
	select {
	case l, ok := <-lineCh:
		if !ok {
			err := wait()
			t.Fatalf("sandboxed listen produced no output: err=%v stderr=%q", err, stderr.String())
		}
		line = l
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = wait()
		t.Fatalf("sandboxed listen did not report a result; stderr=%q", stderr.String())
	}
	if strings.HasPrefix(line, "listening ") {
		portStr := strings.TrimPrefix(line, "listening ")
		port, convErr := strconv.Atoi(portStr)
		if convErr != nil {
			t.Fatalf("sandboxed listen reported invalid port %q", line)
		}
		conn, dialErr := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 3*time.Second)
		if dialErr == nil {
			_, _ = conn.Write([]byte("probe"))
			buf := make([]byte, 4)
			n, _ := conn.Read(buf)
			_ = conn.Close()
			t.Fatalf("outside peer exchanged %q with sandboxed listener on port %d", buf[:n], port)
		}
		t.Fatalf("sandboxed listen was allowed on port %d (outside dial: %v)", port, dialErr)
	}
	waitErr = wait()
	if !strings.HasPrefix(line, "listen-denied ") || !strings.Contains(line, "Operation not permitted") {
		t.Fatalf("sandboxed listen = %q, want permission denial; stderr=%q", line, stderr.String())
	}
	if waitErr == nil {
		t.Fatalf("sandboxed listen exited 0; output=%q", line)
	} else if exitErr, ok := waitErr.(*exec.ExitError); !ok || exitErr.ExitCode() != 7 {
		t.Fatalf("sandboxed listen exit = %v, want 7; output=%q stderr=%q", waitErr, line, stderr.String())
	}
}

// TestLinuxSandboxDeniesTCPFastOpen proves sendto and sendmsg with
// MSG_FASTOPEN are denied inside the real Linux sandbox and cannot reach an
// outside TCP listener. Kernels before the Landlock TCP Fast Open fix
// (33cb713db016, upstream v7.2) do not check MSG_FASTOPEN on connect, so the
// seccomp filter denies the flag itself. It also proves TCP_ULP is denied, since
// converting the socket to SMC avoids the Landlock connect check on some kernels.
func TestLinuxSandboxDeniesTCPFastOpen(t *testing.T) {
	if os.Getenv("RUN_SANDBOX_VERIFY") != "1" {
		t.Skip("set RUN_SANDBOX_VERIFY=1 to run Linux sandbox integration tests")
	}
	if err := SandboxSupported(); err != nil {
		t.Fatalf("verification sandbox unavailable: %v", err)
	}
	_, _, ws := createSandboxIntegrationWorkspace(t, "sandbox-fast-open")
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
	listener, accepts, started := startAcceptCounter("127.0.0.1:0")
	if !started {
		t.Fatal("start outside TCP listener")
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	// The seccomp filter must deny MSG_FASTOPEN with EPERM (errno 1) for both
	// sendto and sendmsg, regardless of whether the kernel also blocks it.
	const script = `import socket, sys
port = int(sys.argv[1])
addr = ("127.0.0.1", port)
failed = False
for name, attempt in (
    ("sendto", lambda s: s.sendto(b"probe", 0x20000000, addr)),
    ("sendmsg", lambda s: s.sendmsg([b"probe"], [], 0x20000000, addr)),
    ("ulp", lambda s: s.setsockopt(socket.IPPROTO_TCP, 31, b"smc")),
):
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        attempt(s)
    except OSError as e:
        print(f"{name}-denied errno={e.errno} {e.strerror}", flush=True)
        if e.errno != 1:
            failed = True
    else:
        print(f"{name}-allowed", flush=True)
        failed = True
    finally:
        s.close()
sys.exit(1 if failed else 0)
`
	res, err := sb.RunVerify(ctx, 30*time.Second, python, "-c", script, strconv.Itoa(port))
	if err != nil {
		t.Fatalf("sandboxed fast open: %v", err)
	}
	if res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("sandboxed fast open was not denied: res=%+v", res)
	}
	for _, name := range []string{"sendto-denied", "sendmsg-denied", "ulp-denied"} {
		if !strings.Contains(res.Stdout, name+" errno=1") {
			t.Fatalf("sandboxed fast open output missing %s EPERM: stdout=%q stderr=%q", name, res.Stdout, res.Stderr)
		}
	}
	if got := accepts.Load(); got != 0 {
		t.Fatalf("outside TCP listener accepted %d connection(s) from sandboxed MSG_FASTOPEN", got)
	}
}
