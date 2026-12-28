package workspace

import (
	"fmt"
	"runtime"
)

const (
	x32SyscallBit   = 0x40000000
	errnoPermission = 1
)

const (
	seccompRetAllow = 0x7fff0000
	seccompRetErrno = 0x00050000

	// ioctl commands that set inode flags or attributes (chattr family).
	fsIocSetFlags     = 0x40086602
	fsIoc32SetFlags   = 0x40046602
	fsIocFsSetXattr   = 0x401c5820
	fsIocSetVersion   = 0x40087602
	fsIoc32SetVersion = 0x40047602

	afUnix         = 1
	afInet         = 2
	afInet6        = 10
	afNetlink      = 16
	sockStream     = 1
	socketTypeMask = 0xfff7f7ff
	ipprotoTCP     = 6
	msgFastOpen    = 0x20000000
	tcpULP         = 31
)

const (
	auditArchX86_64  = 0xC000003E
	auditArchAArch64 = 0xC00000B7
)

func linuxSandboxArch() (seccompArch, error) {
	return linuxArchFor(runtime.GOARCH)
}

func linuxArchFor(goarch string) (seccompArch, error) {
	// Denied syscalls close cross-process and mount-based escape routes:
	// ptrace/process_vm, mount API and namespace entry, bpf, and io_uring.
	// listen is denied for every socket type because seccomp cannot inspect a
	// socket's type from its file descriptor: Landlock denies TCP bind, but
	// listen() on an unbound TCP socket makes the kernel assign a port and
	// accept peers, so Unix-domain socket listeners also fail on Linux.
	// They also deny every chmod/chown/utime/xattr-set call, path- and fd-based:
	// Landlock does not govern metadata changes, seccomp cannot inspect paths,
	// and an fd to an outside file is obtainable (open with access mode 3 asks
	// Landlock for no right), so these could alter operator-owned files outside
	// the writable roots. ponytail: blanket denial also blocks them inside the
	// workspace; a seccomp user-notification supervisor could allow those.
	switch goarch {
	case "amd64":
		return seccompArch{
			socketNR:     41,
			ioctlNR:      16,
			sendtoNR:     44,
			sendmsgNR:    46,
			sendmmsgNR:   307,
			setsockoptNR: 54,
			auditArch:    auditArchX86_64,
			deniedSyscalls: []uint32{
				50,  // listen
				90,  // chmod
				91,  // fchmod
				92,  // chown
				93,  // fchown
				94,  // lchown
				132, // utime
				235, // utimes
				260, // fchownat
				261, // futimesat
				268, // fchmodat
				280, // utimensat
				188, // setxattr
				189, // lsetxattr
				190, // fsetxattr
				197, // removexattr
				198, // lremovexattr
				199, // fremovexattr
				452, // fchmodat2
				463, // setxattrat
				466, // removexattrat
				469, // file_setattr
				101, // ptrace
				155, // pivot_root
				161, // chroot
				165, // mount
				166, // umount2
				272, // unshare
				308, // setns
				310, // process_vm_readv
				311, // process_vm_writev
				321, // bpf
				425, // io_uring_setup
				428, // open_tree
				429, // move_mount
				430, // fsopen
				431, // fsconfig
				432, // fsmount
				433, // fspick
				442, // mount_setattr
			},
		}, nil
	case "arm64":
		return seccompArch{
			socketNR:     198,
			ioctlNR:      29,
			sendtoNR:     206,
			sendmsgNR:    211,
			sendmmsgNR:   269,
			setsockoptNR: 208,
			auditArch:    auditArchAArch64,
			deniedSyscalls: []uint32{
				201, // listen
				5,   // setxattr
				6,   // lsetxattr
				7,   // fsetxattr
				14,  // removexattr
				15,  // lremovexattr
				16,  // fremovexattr
				52,  // fchmod
				53,  // fchmodat
				54,  // fchownat
				55,  // fchown
				88,  // utimensat
				452, // fchmodat2
				463, // setxattrat
				466, // removexattrat
				469, // file_setattr
				39,  // umount2
				40,  // mount
				41,  // pivot_root
				51,  // chroot
				97,  // unshare
				117, // ptrace
				268, // setns
				270, // process_vm_readv
				271, // process_vm_writev
				280, // bpf
				425, // io_uring_setup
				428, // open_tree
				429, // move_mount
				430, // fsopen
				431, // fsconfig
				432, // fsmount
				433, // fspick
				442, // mount_setattr
			},
		}, nil
	default:
		return seccompArch{}, fmt.Errorf("linux verification sandbox is unsupported on architecture %s; supported: amd64, arm64", goarch)
	}
}

type seccompArch struct {
	socketNR       uint32
	ioctlNR        uint32
	sendtoNR       uint32
	sendmsgNR      uint32
	sendmmsgNR     uint32
	setsockoptNR   uint32
	auditArch      uint32
	deniedSyscalls []uint32
}

const (
	bpfLD  = 0x00
	bpfW   = 0x00
	bpfABS = 0x20

	bpfJMP = 0x05
	bpfJEQ = 0x10
	bpfJGE = 0x30
	bpfK   = 0x00

	bpfALU = 0x04
	bpfAND = 0x50

	bpfRET = 0x06
)

type sockFilter struct {
	Code uint16
	Jt   uint8
	Jf   uint8
	K    uint32
}

type sockFprog struct {
	Len    uint16
	_      [6]byte
	Filter *sockFilter
}

type bpfFixup struct {
	idx    int
	jt, jf string
}

type bpfAsm struct {
	ins    []sockFilter
	fixups []bpfFixup
	labels map[string]int
}

func newBPFAsm() *bpfAsm {
	return &bpfAsm{labels: map[string]int{}}
}

func (a *bpfAsm) emit(code uint16, k uint32) int {
	a.ins = append(a.ins, sockFilter{Code: code, K: k})
	return len(a.ins) - 1
}

func (a *bpfAsm) jump(code uint16, k uint32, jt, jf string) int {
	idx := a.emit(code, k)
	a.fixups = append(a.fixups, bpfFixup{idx: idx, jt: jt, jf: jf})
	return idx
}

func (a *bpfAsm) label(name string) {
	a.labels[name] = len(a.ins)
}

func (a *bpfAsm) build() ([]sockFilter, error) {
	for _, fixup := range a.fixups {
		if fixup.jt != "" {
			target, ok := a.labels[fixup.jt]
			if !ok {
				return nil, fmt.Errorf("seccomp filter: missing label %q", fixup.jt)
			}
			offset := target - (fixup.idx + 1)
			if offset < 0 || offset > 255 {
				return nil, fmt.Errorf("seccomp filter: jump %s out of range (%d)", fixup.jt, offset)
			}
			a.ins[fixup.idx].Jt = uint8(offset)
		}
		if fixup.jf != "" {
			target, ok := a.labels[fixup.jf]
			if !ok {
				return nil, fmt.Errorf("seccomp filter: missing label %q", fixup.jf)
			}
			offset := target - (fixup.idx + 1)
			if offset < 0 || offset > 255 {
				return nil, fmt.Errorf("seccomp filter: jump %s out of range (%d)", fixup.jf, offset)
			}
			a.ins[fixup.idx].Jf = uint8(offset)
		}
	}
	return a.ins, nil
}

func buildSeccompFilter(arch seccompArch) ([]sockFilter, error) {
	a := newBPFAsm()
	// Reject non-native syscall ABIs (compat and x32) so the socket filter
	// cannot be bypassed with a different syscall table.
	a.emit(bpfLD|bpfW|bpfABS, 4) // seccomp_data.arch
	a.jump(bpfJMP|bpfJEQ|bpfK, arch.auditArch, "", "deny")
	a.emit(bpfLD|bpfW|bpfABS, 0) // seccomp_data.nr
	a.jump(bpfJMP|bpfJGE|bpfK, x32SyscallBit, "deny", "")
	for _, nr := range arch.deniedSyscalls {
		a.jump(bpfJMP|bpfJEQ|bpfK, nr, "deny", "")
	}
	// ioctl may mutate inode flags on an fd obtained without a Landlock right.
	a.jump(bpfJMP|bpfJEQ|bpfK, arch.ioctlNR, "", "notioctl")
	a.emit(bpfLD|bpfW|bpfABS, 24) // args[1]: command (the kernel uses the low 32 bits)
	for _, cmd := range []uint32{fsIocSetFlags, fsIoc32SetFlags, fsIocFsSetXattr, fsIocSetVersion, fsIoc32SetVersion} {
		a.jump(bpfJMP|bpfJEQ|bpfK, cmd, "deny", "")
	}
	a.emit(bpfLD|bpfW|bpfABS, 0) // restore nr for the checks below
	a.label("notioctl")
	// sendto/sendmsg/sendmmsg with MSG_FASTOPEN can open a TCP connection
	// without connect(). Landlock only added a socket_sendmsg check in
	// 33cb713db016 (upstream v7.2), so kernels before the fix or backport let
	// it bypass the connect restriction. seccomp cannot inspect socket types,
	// so deny the flag on every socket type.
	a.jump(bpfJMP|bpfJEQ|bpfK, arch.sendtoNR, "sendtoflags", "")
	a.jump(bpfJMP|bpfJEQ|bpfK, arch.sendmsgNR, "sendmsgflags", "")
	a.jump(bpfJMP|bpfJEQ|bpfK, arch.sendmmsgNR, "sendmmsgflags", "")
	// TCP_ULP "smc" replaces a TCP socket with an SMC socket whose connect()
	// opens TCP internally. Kernels where Landlock checks sk_is_tcp() skip that
	// socket. No ULP is useful without TCP connections, so deny them all.
	a.jump(bpfJMP|bpfJEQ|bpfK, arch.setsockoptNR, "sockopt", "")
	a.jump(bpfJMP|bpfJEQ|bpfK, arch.socketNR, "socket", "allow")
	a.label("sendtoflags")
	a.emit(bpfLD|bpfW|bpfABS, 40) // args[3]: flags (the kernel uses the low 32 bits)
	a.emit(bpfALU|bpfAND|bpfK, msgFastOpen)
	a.jump(bpfJMP|bpfJEQ|bpfK, 0, "allow", "deny")
	a.label("sendmsgflags")
	a.emit(bpfLD|bpfW|bpfABS, 32) // args[2]: flags (the kernel uses the low 32 bits)
	a.emit(bpfALU|bpfAND|bpfK, msgFastOpen)
	a.jump(bpfJMP|bpfJEQ|bpfK, 0, "allow", "deny")
	a.label("sendmmsgflags")
	a.emit(bpfLD|bpfW|bpfABS, 40) // args[3]: flags (the kernel uses the low 32 bits)
	a.emit(bpfALU|bpfAND|bpfK, msgFastOpen)
	a.jump(bpfJMP|bpfJEQ|bpfK, 0, "allow", "deny")
	a.label("sockopt")
	a.emit(bpfLD|bpfW|bpfABS, 24) // args[1]: level
	a.jump(bpfJMP|bpfJEQ|bpfK, ipprotoTCP, "", "allow")
	a.emit(bpfLD|bpfW|bpfABS, 32) // args[2]: option name
	a.jump(bpfJMP|bpfJEQ|bpfK, tcpULP, "deny", "allow")
	a.label("socket")
	a.emit(bpfLD|bpfW|bpfABS, 16) // args[0]: domain
	a.jump(bpfJMP|bpfJEQ|bpfK, afUnix, "allow", "")
	a.jump(bpfJMP|bpfJEQ|bpfK, afNetlink, "allow", "")
	a.jump(bpfJMP|bpfJEQ|bpfK, afInet, "type", "")
	a.jump(bpfJMP|bpfJEQ|bpfK, afInet6, "type", "deny")
	a.label("type")
	a.emit(bpfLD|bpfW|bpfABS, 24) // args[1]: type
	a.emit(bpfALU|bpfAND|bpfK, socketTypeMask)
	a.jump(bpfJMP|bpfJEQ|bpfK, sockStream, "", "deny")
	a.emit(bpfLD|bpfW|bpfABS, 32) // args[2]: protocol
	a.jump(bpfJMP|bpfJEQ|bpfK, 0, "allow", "")
	a.jump(bpfJMP|bpfJEQ|bpfK, ipprotoTCP, "allow", "deny")
	a.label("deny")
	a.emit(bpfRET|bpfK, seccompRetErrno|uint32(errnoPermission))
	a.label("allow")
	a.emit(bpfRET|bpfK, seccompRetAllow)
	return a.build()
}

// linuxBackendID names the Linux backend for preflight digests. It includes the
// generated filter, so a filter change invalidates earlier preflight records.
func linuxBackendID(goarch string) string {
	id := "linux-landlock-v2-" + goarch
	arch, err := linuxArchFor(goarch)
	if err != nil {
		return id // unsupported architectures are refused by SandboxSupported
	}
	return id + "-" + seccompFilterDigest(arch)
}

func seccompFilterDigest(arch seccompArch) string {
	filter, err := buildSeccompFilter(arch)
	if err != nil {
		return "invalid" // installSeccompFilter refuses to run with this filter
	}
	return DiffHash([]byte(fmt.Sprint(filter)))
}
