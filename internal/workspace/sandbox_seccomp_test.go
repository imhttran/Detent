package workspace

import (
	"encoding/binary"
	"strings"
	"testing"
)

type seccompData struct {
	nr   uint32
	arch uint32
	args [6]uint64
}

func encodeSeccompData(d seccompData) []byte {
	buf := make([]byte, 64)
	binary.LittleEndian.PutUint32(buf[0:4], d.nr)
	binary.LittleEndian.PutUint32(buf[4:8], d.arch)
	for i, arg := range d.args {
		binary.LittleEndian.PutUint64(buf[16+i*8:16+i*8+8], arg)
	}
	return buf
}

func evalSeccompFilter(t *testing.T, filter []sockFilter, data seccompData) uint32 {
	t.Helper()
	buf := encodeSeccompData(data)
	pc := 0
	var acc uint32
	for steps := 0; steps < 1024; steps++ {
		if pc < 0 || pc >= len(filter) {
			t.Fatalf("seccomp filter pc out of range: %d", pc)
		}
		ins := filter[pc]
		switch ins.Code {
		case bpfLD | bpfW | bpfABS:
			if int(ins.K)+4 > len(buf) {
				t.Fatalf("seccomp load out of range: %d", ins.K)
			}
			acc = binary.LittleEndian.Uint32(buf[ins.K : ins.K+4])
			pc++
		case bpfJMP | bpfJEQ | bpfK:
			if acc == ins.K {
				pc += 1 + int(ins.Jt)
			} else {
				pc += 1 + int(ins.Jf)
			}
		case bpfJMP | bpfJGE | bpfK:
			if acc >= ins.K {
				pc += 1 + int(ins.Jt)
			} else {
				pc += 1 + int(ins.Jf)
			}
		case bpfALU | bpfAND | bpfK:
			acc &= ins.K
			pc++
		case bpfRET | bpfK:
			return ins.K
		default:
			t.Fatalf("unexpected opcode %#x at %d", ins.Code, pc)
		}
	}
	t.Fatal("seccomp filter did not return")
	return 0
}

// metadataSyscalls lists mode/owner/time/xattr mutators that must stay denied.
var metadataSyscalls = map[string][]uint32{
	"amd64": {90, 91, 92, 93, 94, 132, 235, 260, 261, 268, 280, 188, 189, 190, 197, 198, 199, 452},
	"arm64": {52, 53, 54, 55, 88, 5, 6, 7, 14, 15, 16, 452},
}

// listenSyscalls must be denied: listen() on an unbound TCP socket makes the
// kernel assign a port and accept peers without a Landlock-checked bind().
var listenSyscalls = map[string]uint32{
	"amd64": 50,
	"arm64": 201,
}

// fastOpenSyscalls are allowed except when MSG_FASTOPEN is set: the flag can
// open a TCP connection without a Landlock-checked connect() on older kernels.
var fastOpenSyscalls = map[string]map[string]uint32{
	"amd64": {"sendto": 44, "sendmsg": 46, "sendmmsg": 307},
	"arm64": {"sendto": 206, "sendmsg": 211, "sendmmsg": 269},
}

// setsockoptSyscalls are allowed except for TCP_ULP, which can turn a TCP
// socket into an SMC socket that some kernels' Landlock checks skip.
var setsockoptSyscalls = map[string]uint32{
	"amd64": 54,
	"arm64": 208,
}

func TestSeccompFilterPolicy(t *testing.T) {
	allow := uint32(seccompRetAllow)
	deny := seccompRetErrno | uint32(errnoPermission)
	for _, archName := range []string{"amd64", "arm64"} {
		arch, err := linuxArchFor(archName)
		if err != nil {
			t.Fatalf("linuxArchFor(%q): %v", archName, err)
		}
		filter, err := buildSeccompFilter(arch)
		if err != nil {
			t.Fatalf("buildSeccompFilter(%s): %v", archName, err)
		}
		if len(filter) == 0 || len(filter) > 4096 {
			t.Fatalf("%s filter length = %d", archName, len(filter))
		}
		sendtoNR := fastOpenSyscalls[archName]["sendto"]
		sendmsgNR := fastOpenSyscalls[archName]["sendmsg"]
		sendmmsgNR := fastOpenSyscalls[archName]["sendmmsg"]
		if arch.sendtoNR != sendtoNR || arch.sendmsgNR != sendmsgNR || arch.sendmmsgNR != sendmmsgNR {
			t.Fatalf("%s send syscall numbers = %d/%d/%d, want %d/%d/%d", archName, arch.sendtoNR, arch.sendmsgNR, arch.sendmmsgNR, sendtoNR, sendmsgNR, sendmmsgNR)
		}
		setsockoptNR := setsockoptSyscalls[archName]
		allowed := []struct {
			name string
			data seccompData
		}{
			{"non-socket syscall", seccompData{nr: 1000, arch: arch.auditArch}},
			{"unix socket", seccompData{nr: arch.socketNR, arch: arch.auditArch, args: [6]uint64{afUnix, sockStream}}},
			{"netlink socket", seccompData{nr: arch.socketNR, arch: arch.auditArch, args: [6]uint64{afNetlink, 3}}},
			{"inet tcp socket", seccompData{nr: arch.socketNR, arch: arch.auditArch, args: [6]uint64{afInet, sockStream, ipprotoTCP}}},
			{"inet default protocol", seccompData{nr: arch.socketNR, arch: arch.auditArch, args: [6]uint64{afInet, sockStream, 0}}},
			{"ioctl TCGETS", seccompData{nr: arch.ioctlNR, arch: arch.auditArch, args: [6]uint64{0, 0x5401}}},
			{"ioctl whose command equals the socket nr", seccompData{nr: arch.ioctlNR, arch: arch.auditArch, args: [6]uint64{0, uint64(arch.socketNR)}}},
			{"inet6 tcp with flags", seccompData{nr: arch.socketNR, arch: arch.auditArch, args: [6]uint64{afInet6, sockStream | 0x80000 | 0x800, ipprotoTCP}}},
			{"setsockopt TCP_NODELAY", seccompData{nr: setsockoptNR, arch: arch.auditArch, args: [6]uint64{0, ipprotoTCP, 1}}},
			{"setsockopt option 31 at another level", seccompData{nr: setsockoptNR, arch: arch.auditArch, args: [6]uint64{0, 1, tcpULP}}},
			{"sendto without MSG_FASTOPEN", seccompData{nr: sendtoNR, arch: arch.auditArch, args: [6]uint64{0, 0, 0, 0x40}}},
			{"sendmsg without MSG_FASTOPEN", seccompData{nr: sendmsgNR, arch: arch.auditArch, args: [6]uint64{0, 0, 0x40}}},
			{"sendmmsg without MSG_FASTOPEN", seccompData{nr: sendmmsgNR, arch: arch.auditArch, args: [6]uint64{0, 0, 0, 0x40}}},
		}
		for _, tc := range allowed {
			if got := evalSeccompFilter(t, filter, tc.data); got != allow {
				t.Errorf("%s %s = %#x, want allow %#x", archName, tc.name, got, allow)
			}
		}
		denied := []struct {
			name string
			data seccompData
		}{
			{"foreign arch", seccompData{nr: 1000, arch: arch.auditArch ^ 0x1000}},
			{"x32 syscall", seccompData{nr: x32SyscallBit | arch.socketNR, arch: arch.auditArch}},
			{"listen", seccompData{nr: listenSyscalls[archName], arch: arch.auditArch}},
			{"setsockopt TCP_ULP", seccompData{nr: setsockoptNR, arch: arch.auditArch, args: [6]uint64{0, ipprotoTCP, tcpULP}}},
			{"setsockopt TCP_ULP with high bits", seccompData{nr: setsockoptNR, arch: arch.auditArch, args: [6]uint64{0, 1<<40 | ipprotoTCP, 1<<40 | tcpULP}}},
			{"sendto MSG_FASTOPEN", seccompData{nr: sendtoNR, arch: arch.auditArch, args: [6]uint64{0, 0, 0, msgFastOpen}}},
			{"sendmsg MSG_FASTOPEN", seccompData{nr: sendmsgNR, arch: arch.auditArch, args: [6]uint64{0, 0, msgFastOpen}}},
			{"sendmmsg MSG_FASTOPEN", seccompData{nr: sendmmsgNR, arch: arch.auditArch, args: [6]uint64{0, 0, 0, msgFastOpen}}},
			{"sendto MSG_FASTOPEN with other flags", seccompData{nr: sendtoNR, arch: arch.auditArch, args: [6]uint64{0, 0, 0, msgFastOpen | 0x40}}},
			{"udp socket", seccompData{nr: arch.socketNR, arch: arch.auditArch, args: [6]uint64{afInet, 2, 17}}},
			{"raw socket", seccompData{nr: arch.socketNR, arch: arch.auditArch, args: [6]uint64{afInet6, 3, 17}}},
			{"sctp stream socket", seccompData{nr: arch.socketNR, arch: arch.auditArch, args: [6]uint64{afInet, sockStream, 132}}},
			{"packet socket", seccompData{nr: arch.socketNR, arch: arch.auditArch, args: [6]uint64{17, 3, 0}}},
			{"ioctl FS_IOC_SETFLAGS", seccompData{nr: arch.ioctlNR, arch: arch.auditArch, args: [6]uint64{0, fsIocSetFlags}}},
			{"ioctl FS_IOC32_SETFLAGS", seccompData{nr: arch.ioctlNR, arch: arch.auditArch, args: [6]uint64{0, fsIoc32SetFlags}}},
			{"ioctl FS_IOC_FSSETXATTR", seccompData{nr: arch.ioctlNR, arch: arch.auditArch, args: [6]uint64{0, fsIocFsSetXattr}}},
			{"ioctl FS_IOC_SETVERSION", seccompData{nr: arch.ioctlNR, arch: arch.auditArch, args: [6]uint64{0, fsIocSetVersion}}},
			{"ioctl FS_IOC32_SETVERSION with high bits", seccompData{nr: arch.ioctlNR, arch: arch.auditArch, args: [6]uint64{0, 1<<40 | fsIoc32SetVersion}}},
			{"denied first syscall", seccompData{nr: arch.deniedSyscalls[0], arch: arch.auditArch}},
			{"denied last syscall", seccompData{nr: arch.deniedSyscalls[len(arch.deniedSyscalls)-1], arch: arch.auditArch}},
		}
		for _, tc := range denied {
			if got := evalSeccompFilter(t, filter, tc.data); got != deny {
				t.Errorf("%s %s = %#x, want deny %#x", archName, tc.name, got, deny)
			}
		}
		// fd-based mutators must be denied too: an fd to an outside file is
		// obtainable via open(O_ACCMODE).
		for _, nr := range metadataSyscalls[archName] {
			found := false
			for _, d := range arch.deniedSyscalls {
				found = found || d == nr
			}
			if !found {
				t.Errorf("%s: metadata syscall %d is not denied", archName, nr)
			}
		}
		listenNR := listenSyscalls[archName]
		found := false
		for _, d := range arch.deniedSyscalls {
			found = found || d == listenNR
		}
		if !found {
			t.Errorf("%s: listen syscall %d is not denied", archName, listenNR)
		}
		for _, nr := range arch.deniedSyscalls {
			if got := evalSeccompFilter(t, filter, seccompData{nr: nr, arch: arch.auditArch}); got != deny {
				t.Errorf("%s denied syscall %d = %#x, want deny", archName, nr, got)
			}
		}
	}
}

func TestLinuxArchRejectsUnsupportedArchitecture(t *testing.T) {
	if _, err := linuxArchFor("mips"); err == nil {
		t.Fatal("unsupported Linux architecture must be rejected")
	}
}

func TestLinuxBackendIDTracksSeccompFilter(t *testing.T) {
	for _, archName := range []string{"amd64", "arm64"} {
		arch, err := linuxArchFor(archName)
		if err != nil {
			t.Fatalf("linuxArchFor(%q): %v", archName, err)
		}
		digest := seccompFilterDigest(arch)
		if id := linuxBackendID(archName); !strings.HasSuffix(id, "-"+digest) {
			t.Errorf("%s backend ID %q does not include filter digest %q", archName, id, digest)
		}
		changed := arch
		changed.deniedSyscalls = arch.deniedSyscalls[1:]
		if seccompFilterDigest(changed) == digest {
			t.Errorf("%s filter digest did not change when a denied syscall was removed", archName)
		}
	}
}
