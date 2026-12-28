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

	afUnix         = 1
	afInet         = 2
	afInet6        = 10
	afNetlink      = 16
	sockStream     = 1
	socketTypeMask = 0xfff7f7ff
	ipprotoTCP     = 6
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
	// They also deny the path-based chmod/chown/utime family: Landlock does not
	// govern metadata changes and seccomp cannot inspect paths, so these could
	// alter operator-owned files outside the writable roots. fd-based variants
	// (fchmod, fchown, futimens) stay allowed because an fd cannot be opened for
	// a path Landlock denies.
	switch goarch {
	case "amd64":
		return seccompArch{
			socketNR:    41,
			utimensatNR: 280,
			auditArch:   auditArchX86_64,
			deniedSyscalls: []uint32{
				90,  // chmod
				92,  // chown
				94,  // lchown
				132, // utime
				235, // utimes
				260, // fchownat
				261, // futimesat
				268, // fchmodat
				452, // fchmodat2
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
			socketNR:    198,
			utimensatNR: 88,
			auditArch:   auditArchAArch64,
			deniedSyscalls: []uint32{
				53,  // fchmodat
				54,  // fchownat
				452, // fchmodat2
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
	utimensatNR    uint32 // allowed only with a NULL path (futimens)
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
	a.jump(bpfJMP|bpfJEQ|bpfK, arch.utimensatNR, "", "notutime")
	a.emit(bpfLD|bpfW|bpfABS, 24) // args[1]: pathname, low word
	a.jump(bpfJMP|bpfJEQ|bpfK, 0, "", "deny")
	a.emit(bpfLD|bpfW|bpfABS, 28) // pathname, high word
	a.jump(bpfJMP|bpfJEQ|bpfK, 0, "allow", "deny")
	a.label("notutime")
	a.jump(bpfJMP|bpfJEQ|bpfK, arch.socketNR, "", "allow")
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
